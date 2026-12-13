package tests

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"strings"
	"sync"
	"testing"

	"github.com/TMS360/backend-pkg/consts"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/TMS360/backend-pkg/tmsdb"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// DEV-5501. The shared event writer lost a history row with one log line and no
// alert, and a run with no user wrote a row no company can read. These walk the
// real writer: a business change that commits while its history row fails, and
// the company-scoped system actor a scheduler or Kafka handler now uses.

// --- a Postgres stand-in that can fail one statement -------------------------

// outboxFailure is the shared switchboard for the fake driver: tests set
// failOutbox and read back the statements and the values that reached it.
var outboxFailure = struct {
	sync.Mutex
	failOutbox bool
	statements []string
	outboxArgs []driver.Value
	committed  bool
}{}

func resetOutboxFailure(failOutbox bool) {
	outboxFailure.Lock()
	defer outboxFailure.Unlock()
	outboxFailure.failOutbox = failOutbox
	outboxFailure.statements = nil
	outboxFailure.outboxArgs = nil
	outboxFailure.committed = false
}

func outboxSQL() []string {
	outboxFailure.Lock()
	defer outboxFailure.Unlock()
	return append([]string(nil), outboxFailure.statements...)
}

type fakePGDriver struct{}

func (fakePGDriver) Open(string) (driver.Conn, error) { return fakePGConn{}, nil }

type fakePGConn struct{}

func (fakePGConn) Prepare(query string) (driver.Stmt, error) { return fakePGStmt{query: query}, nil }
func (fakePGConn) Close() error                              { return nil }
func (fakePGConn) Begin() (driver.Tx, error)                 { return fakePGTx{}, nil }

type fakePGTx struct{}

func (fakePGTx) Commit() error {
	outboxFailure.Lock()
	defer outboxFailure.Unlock()
	outboxFailure.committed = true
	return nil
}
func (fakePGTx) Rollback() error { return nil }

type fakePGStmt struct{ query string }

func (fakePGStmt) Close() error  { return nil }
func (fakePGStmt) NumInput() int { return -1 }

func (s fakePGStmt) Exec(args []driver.Value) (driver.Result, error) {
	outboxFailure.Lock()
	defer outboxFailure.Unlock()
	outboxFailure.statements = append(outboxFailure.statements, s.query)

	if strings.Contains(s.query, "outbox_events") {
		outboxFailure.outboxArgs = append([]driver.Value(nil), args...)
		if outboxFailure.failOutbox {
			// What a dropped connection looks like to the writer: the insert
			// fails and the savepoint rollback puts the transaction back.
			return nil, &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}
		}
	}
	return fakePGResult{}, nil
}

// fakePGResult answers both of database/sql's result questions; gorm asks for
// the insert id even when nothing returns one.
type fakePGResult struct{}

func (fakePGResult) LastInsertId() (int64, error) { return 0, nil }
func (fakePGResult) RowsAffected() (int64, error) { return 1, nil }

func (fakePGStmt) Query([]driver.Value) (driver.Rows, error) {
	return nil, driver.ErrSkip
}

func init() { sql.Register("dev5501-outbox", fakePGDriver{}) }

func newFakeTM(t *testing.T) tmsdb.TransactionManager {
	t.Helper()
	sqlDB, err := sql.Open("dev5501-outbox", "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })

	db, err := gorm.Open(
		postgres.New(postgres.Config{Conn: sqlDB, WithoutReturning: true}),
		&gorm.Config{SkipDefaultTransaction: true, Logger: logger.Discard},
	)
	require.NoError(t, err)
	return tmsdb.NewGormTransactionManager(db, "pkg-test")
}

type userCtxFn func(context.Context) context.Context

// --- AC1: the save survives a lost history row, and the loss is reported -----

func TestDev5501_FailedHistoryWriteIsReportedAndTheSaveStillCommits(t *testing.T) {
	resetOutboxFailure(true)
	logs := captureLogs(t)
	tm := newFakeTM(t)

	companyID := uuid.New()
	userID := uuid.New()
	ctx := middleware.WithActor(context.Background(), &consts.Actor{
		ID:     userID,
		Claims: &consts.UserClaims{UserID: userID, CompanyID: &companyID},
	})
	tripID := uuid.New()

	err := tm.WithTransaction(ctx, func(txCtx context.Context) error {
		if err := tm.GetDB(txCtx).Exec("UPDATE trips SET status = ? WHERE id = ?", "DELIVERED", tripID).Error; err != nil {
			return err
		}
		// The history write fails inside the same transaction.
		return tm.Publish(txCtx, "trips", "trip.updated", tripID, map[string]string{"status": "DELIVERED"})
	})

	require.NoError(t, err, "a lost history row never blocks the save")

	sqls := outboxSQL()
	assert.Contains(t, strings.Join(sqls, "\n"), "UPDATE trips", "the user's change still ran")
	assert.Contains(t, strings.Join(sqls, "\n"), "ROLLBACK TO SAVEPOINT publish_sp",
		"only the history insert is undone")
	outboxFailure.Lock()
	committed := outboxFailure.committed
	outboxFailure.Unlock()
	assert.True(t, committed, "the business transaction committed")

	logged := logs.String()
	assert.Contains(t, logged, "history event lost")
	assert.Contains(t, logged, `"entity_type":"trips"`)
	assert.Contains(t, logged, `"action":"trip.updated"`)
	assert.Contains(t, logged, tripID.String(), "the alert names the record id")
}

// Edge — outside a transaction the writer still hands the error to its caller,
// as it did before: there is no savepoint to undo and the caller decides.
func TestDev5501_OutsideATransactionTheErrorStillReachesTheCaller(t *testing.T) {
	resetOutboxFailure(true)
	captureLogs(t)
	tm := newFakeTM(t)

	companyID := uuid.New()
	userID := uuid.New()
	ctx := middleware.WithActor(context.Background(), &consts.Actor{
		ID:     userID,
		Claims: &consts.UserClaims{UserID: userID, CompanyID: &companyID},
	})

	err := tm.Publish(ctx, "trips", "trip.updated", uuid.New(), map[string]string{"status": "DELIVERED"})

	require.Error(t, err, "the caller reports this one itself")
}

// --- AC3: a system run with a company writes its row for that company --------

func TestDev5501_CompanySystemActorStampsTheCompanyAndNoActor(t *testing.T) {
	companyID := uuid.New()

	cases := []struct {
		name        string
		ctx         userCtxFn
		wantCompany *uuid.UUID
	}{
		{
			name:        "scheduler or Kafka run with a company",
			ctx:         func(ctx context.Context) context.Context { return middleware.WithCompanySystemActor(ctx, companyID) },
			wantCompany: &companyID,
		},
		{
			name:        "bare system run",
			ctx:         middleware.WithSystemActor,
			wantCompany: nil,
		},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resetOutboxFailure(false)
			captureLogs(t)
			tm := newFakeTM(t)
			tripID := uuid.New()

			require.NoError(t, tm.Publish(c.ctx(context.Background()), "trips", "trip.updated", tripID, map[string]string{"status": "DELIVERED"}))

			payload := outboxPayload(t)
			if c.wantCompany == nil {
				assert.Nil(t, payload.CompanyID, "a bare system run has no company to stamp")
			} else {
				require.NotNil(t, payload.CompanyID, "the row must carry the company or no company can read it")
				assert.Equal(t, companyID.String(), *payload.CompanyID)
			}
			// The Activity page reads a row as "System" only when no actor id is
			// stored; a zero uuid would read as a person.
			assert.Nil(t, payload.ActorID, "a system run stores no actor id")
			assert.Empty(t, payload.Participants, "and takes part as nobody")
		})
	}
}

// AC4 — a run with no user and no company is reported as lost, not skipped in
// silence. The row is still written; it is simply unreadable, which is the loss.
func TestDev5501_RunWithNoUserAndNoCompanyIsReportedLost(t *testing.T) {
	cases := []struct {
		name       string
		ctx        userCtxFn
		wantReport bool
	}{
		{"no actor at all", func(ctx context.Context) context.Context { return ctx }, true},
		{"bare system actor", middleware.WithSystemActor, true},
		{"system actor with a company", func(ctx context.Context) context.Context {
			return middleware.WithCompanySystemActor(ctx, uuid.New())
		}, false},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			resetOutboxFailure(false)
			logs := captureLogs(t)
			tm := newFakeTM(t)

			require.NoError(t, tm.Publish(c.ctx(context.Background()), "trips", "trip.updated", uuid.New(), map[string]string{"status": "DELIVERED"}))

			if c.wantReport {
				assert.Contains(t, logs.String(), "history event lost")
				assert.Contains(t, logs.String(), `"err":"no company"`)
			} else {
				assert.NotContains(t, logs.String(), "history event lost")
			}
		})
	}
}

// A real user is never reported for "no company": their id is on the row, so
// the history is theirs to find even when the token carries no company.
func TestDev5501_UserWithoutACompanyIsNotReportedLost(t *testing.T) {
	resetOutboxFailure(false)
	logs := captureLogs(t)
	tm := newFakeTM(t)

	userID := uuid.New()
	ctx := middleware.WithActor(context.Background(), &consts.Actor{
		ID:     userID,
		Claims: &consts.UserClaims{UserID: userID},
	})

	require.NoError(t, tm.Publish(ctx, "trips", "trip.updated", uuid.New(), map[string]string{"status": "DELIVERED"}))

	assert.NotContains(t, logs.String(), "history event lost")
}

// --- helpers -----------------------------------------------------------------

// outboxEventPayload is the part of the written payload these tests read back.
type outboxEventPayload struct {
	ActorID      *string `json:"actor_id"`
	CompanyID    *string `json:"company_id"`
	EntityType   string  `json:"entity_type"`
	Action       string  `json:"action"`
	Participants []struct {
		ID string `json:"id"`
	} `json:"participants"`
}

// outboxPayload decodes the jsonb payload the writer handed to Postgres.
func outboxPayload(t *testing.T) outboxEventPayload {
	t.Helper()
	outboxFailure.Lock()
	args := append([]driver.Value(nil), outboxFailure.outboxArgs...)
	outboxFailure.Unlock()

	require.NotEmpty(t, args, "the outbox insert ran")
	for _, a := range args {
		s, ok := a.(string)
		if !ok || !strings.HasPrefix(s, "{") {
			continue
		}
		var p outboxEventPayload
		if err := json.Unmarshal([]byte(s), &p); err == nil && p.EntityType != "" {
			return p
		}
	}
	t.Fatalf("no event payload among the insert values: %v", args)
	return outboxEventPayload{}
}
