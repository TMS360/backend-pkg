package tests

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TMS360/backend-pkg/middleware"
	"github.com/TMS360/backend-pkg/tmsdb"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type txCtxDriver struct{}

func (txCtxDriver) Open(string) (driver.Conn, error) { return txCtxConn{}, nil }

type txCtxConn struct{}

func (txCtxConn) Prepare(string) (driver.Stmt, error) { return txCtxStmt{}, nil }
func (txCtxConn) Close() error                        { return nil }
func (txCtxConn) Begin() (driver.Tx, error)           { return txCtxTx{}, nil }

func (txCtxConn) BeginTx(ctx context.Context, _ driver.TxOptions) (driver.Tx, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return txCtxTx{}, nil
}

type txCtxTx struct{}

func (txCtxTx) Commit() error   { return nil }
func (txCtxTx) Rollback() error { return nil }

type txCtxStmt struct{}

func (txCtxStmt) Close() error                               { return nil }
func (txCtxStmt) NumInput() int                              { return -1 }
func (txCtxStmt) Exec([]driver.Value) (driver.Result, error) { return fakePGResult{}, nil }
func (txCtxStmt) Query([]driver.Value) (driver.Rows, error)  { return nil, driver.ErrSkip }

func init() { sql.Register("tx-ctx-pool-test", txCtxDriver{}) }

func newSingleConnTM(t *testing.T) (*tmsdb.GormTransactionManager, *sql.DB) {
	t.Helper()
	sqlDB, err := sql.Open("tx-ctx-pool-test", "")
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(1)
	sqlDB.SetMaxIdleConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })

	db, err := gorm.Open(
		postgres.New(postgres.Config{Conn: sqlDB, WithoutReturning: true}),
		&gorm.Config{SkipDefaultTransaction: true, Logger: logger.Discard},
	)
	require.NoError(t, err)

	tm, ok := tmsdb.NewGormTransactionManager(db, "pkg-test").(*tmsdb.GormTransactionManager)
	require.True(t, ok)
	return tm, sqlDB
}

func TestWithTransaction_CancelledContextStopsWaitingOnSaturatedPool(t *testing.T) {
	tm, sqlDB := newSingleConnTM(t)

	var outboxCommits atomic.Int32
	tm.SetOnOutboxCommit(func() { outboxCommits.Add(1) })

	txStarted := make(chan struct{})
	releaseTx := make(chan struct{})
	holderDone := make(chan error, 1)

	go func() {
		holderDone <- tm.WithTransaction(context.Background(), func(txCtx context.Context) error {
			close(txStarted)
			<-releaseTx
			return nil
		})
	}()

	<-txStarted

	// 1) DeadlineExceeded while waiting for the only pool connection.
	deadlineCtx, cancelDeadline := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancelDeadline()

	deadlineErrCh := make(chan error, 1)
	started := time.Now()
	go func() {
		deadlineErrCh <- tm.WithTransaction(deadlineCtx, func(context.Context) error {
			t.Error("transaction body must not run when pool wait times out")
			return nil
		})
	}()

	select {
	case err := <-deadlineErrCh:
		require.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Less(t, time.Since(started), 250*time.Millisecond)
	case <-time.After(500 * time.Millisecond):
		close(releaseTx)
		t.Fatal("WithTransaction hung waiting for a DB connection despite expired context deadline")
	}

	// 2) Explicit cancel while waiting for the only pool connection.
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancelErrCh := make(chan error, 1)
	started = time.Now()
	go func() {
		cancelErrCh <- tm.WithTransaction(cancelCtx, func(context.Context) error {
			t.Error("transaction body must not run when pool wait is cancelled")
			return nil
		})
	}()
	time.Sleep(20 * time.Millisecond)
	cancel()

	select {
	case err := <-cancelErrCh:
		require.ErrorIs(t, err, context.Canceled)
		assert.Less(t, time.Since(started), 250*time.Millisecond)
	case <-time.After(500 * time.Millisecond):
		close(releaseTx)
		t.Fatal("WithTransaction hung waiting for a DB connection despite cancelled context")
	}

	// Release holder and verify pool stays healthy with no leaked connections or phantom outbox wake.
	close(releaseTx)
	require.NoError(t, <-holderDone)
	assert.Equal(t, int32(0), outboxCommits.Load())
	assert.Equal(t, 0, sqlDB.Stats().InUse)

	err := tm.WithTransaction(context.Background(), func(txCtx context.Context) error {
		return tm.GetDB(txCtx).Exec("SELECT 1").Error
	})
	require.NoError(t, err)
	assert.Equal(t, 0, sqlDB.Stats().InUse)
}

func TestWithTransaction_NormalCommitNestedReentrantAndOutboxNotify(t *testing.T) {
	tm, sqlDB := newSingleConnTM(t)

	var outboxCommits atomic.Int32
	tm.SetOnOutboxCommit(func() { outboxCommits.Add(1) })

	baseCtx := middleware.WithCompanySystemActor(context.Background(), uuid.New())

	// Nested WithTransaction on a 1-connection pool must reuse the outer tx without deadlocking,
	// and fire outbox commit notification once when the outer transaction commits.
	err := tm.WithTransaction(baseCtx, func(outerCtx context.Context) error {
		return tm.WithTransaction(outerCtx, func(innerCtx context.Context) error {
			if err := tm.Publish(innerCtx, "shipments", "shipment.updated", uuid.New(), map[string]string{"status": "DELIVERED"}); err != nil {
				return err
			}
			assert.Equal(t, int32(0), outboxCommits.Load(), "outbox notify must wait for outer commit")
			return nil
		})
	})
	require.NoError(t, err)
	assert.Equal(t, int32(1), outboxCommits.Load())
	assert.Equal(t, 0, sqlDB.Stats().InUse)

	// When outer transaction fails, outbox notify must not fire.
	sentinelErr := errors.New("business error")
	err = tm.WithTransaction(baseCtx, func(outerCtx context.Context) error {
		require.NoError(t, tm.Publish(outerCtx, "shipments", "shipment.updated", uuid.New(), map[string]string{"status": "DELIVERED"}))
		return sentinelErr
	})
	require.ErrorIs(t, err, sentinelErr)
	assert.Equal(t, int32(1), outboxCommits.Load(), "failed transaction must not trigger outbox notify")
	assert.Equal(t, 0, sqlDB.Stats().InUse)
}

func TestWithTransaction_NestedOnCancelledOuterContextFailsWithoutLeakingConnection(t *testing.T) {
	tm, sqlDB := newSingleConnTM(t)

	var outboxCommits atomic.Int32
	tm.SetOnOutboxCommit(func() { outboxCommits.Add(1) })

	ctx, cancel := context.WithCancel(context.Background())
	innerCalled := false

	err := tm.WithTransaction(ctx, func(outerCtx context.Context) error {
		cancel()
		return tm.WithTransaction(outerCtx, func(context.Context) error {
			innerCalled = true
			return nil
		})
	})

	require.ErrorIs(t, err, context.Canceled)
	assert.False(t, innerCalled, "nested WithTransaction on cancelled context must fail before running body")
	assert.Equal(t, int32(0), outboxCommits.Load())
	assert.Equal(t, 0, sqlDB.Stats().InUse)
}
