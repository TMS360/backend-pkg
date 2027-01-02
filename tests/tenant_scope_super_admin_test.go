package tests

import (
	"bytes"
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/TMS360/backend-pkg/consts"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/TMS360/backend-pkg/tmsdb"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func superAdminCtx(companyID *uuid.UUID) context.Context {
	return middleware.WithActor(context.Background(), &consts.Actor{
		ID: uuid.New(),
		Claims: &consts.UserClaims{
			CompanyID: companyID,
			Roles:     []string{"super_admin"},
		},
	})
}

func ordinaryUserCtx(companyID uuid.UUID) context.Context {
	return middleware.WithActor(context.Background(), &consts.Actor{
		ID: uuid.New(),
		Claims: &consts.UserClaims{
			CompanyID: &companyID,
			Roles:     []string{"dispatcher"},
		},
	})
}

func newSuperAdminDryRunDB(t *testing.T, plugin *tmsdb.TenantScopePlugin) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(postgres.New(postgres.Config{
		Conn:                 noopConnPool{},
		PreferSimpleProtocol: true,
	}), &gorm.Config{
		DryRun: true,
		Logger: logger.Discard,
	})
	require.NoError(t, err)
	require.NoError(t, db.Use(plugin))
	return db
}

func TestTenantScopePlugin_SuperAdminEnforceMode(t *testing.T) {
	db := newSuperAdminDryRunDB(t, &tmsdb.TenantScopePlugin{
		ServiceName:         "test-svc",
		SuperAdminScopeMode: tmsdb.SuperAdminScopeEnforce,
	})
	companyA := uuid.New()
	id := uuid.New()

	t.Run("super admin with company is scoped on read, update, delete", func(t *testing.T) {
		ctx := superAdminCtx(&companyA)

		var rows []testScopedRecord
		tx := db.WithContext(ctx).Find(&rows)
		require.NoError(t, tx.Error)
		assert.Contains(t, tx.Statement.SQL.String(), `"test_scoped_records".company_id =`)

		tx = db.WithContext(ctx).Model(&testScopedRecord{}).Where("id = ?", id).Update("company_id", companyA)
		require.NoError(t, tx.Error)
		assert.Contains(t, tx.Statement.SQL.String(), `"test_scoped_records".company_id =`)

		tx = db.WithContext(ctx).Where("id = ?", id).Delete(&testScopedRecord{})
		require.NoError(t, tx.Error)
		assert.Contains(t, tx.Statement.SQL.String(), `"test_scoped_records".company_id =`)
	})

	t.Run("super admin with company on shared table sees own or system on read, own only on write", func(t *testing.T) {
		ctx := superAdminCtx(&companyA)

		var rows []testSharedRecord
		tx := db.WithContext(ctx).Find(&rows)
		require.NoError(t, tx.Error)
		assert.Contains(t, tx.Statement.SQL.String(), `"test_shared_records".company_id =`)
		assert.Contains(t, tx.Statement.SQL.String(), `"test_shared_records".is_system =`)

		tx = db.WithContext(ctx).Where("id = ?", id).Delete(&testSharedRecord{})
		require.NoError(t, tx.Error)
		assert.Contains(t, tx.Statement.SQL.String(), `"test_shared_records".company_id =`)
		assert.NotContains(t, tx.Statement.SQL.String(), `"test_shared_records".is_system =`)
	})

	t.Run("super admin with WithAllCompanies bypasses company filter", func(t *testing.T) {
		ctx := tmsdb.WithAllCompanies(superAdminCtx(&companyA))

		var rows []testScopedRecord
		tx := db.WithContext(ctx).Find(&rows)
		require.NoError(t, tx.Error)
		assert.NotContains(t, tx.Statement.SQL.String(), "company_id")

		tx = db.WithContext(ctx).Where("id = ?", id).Delete(&testScopedRecord{})
		require.NoError(t, tx.Error)
		assert.NotContains(t, tx.Statement.SQL.String(), "company_id")
	})

	t.Run("super admin without company in sign-in stays unscoped", func(t *testing.T) {
		ctx := superAdminCtx(nil)

		var rows []testScopedRecord
		tx := db.WithContext(ctx).Find(&rows)
		require.NoError(t, tx.Error)
		assert.NotContains(t, tx.Statement.SQL.String(), "company_id")

		tx = db.WithContext(ctx).Where("id = ?", id).Delete(&testScopedRecord{})
		require.NoError(t, tx.Error)
		assert.NotContains(t, tx.Statement.SQL.String(), "company_id")
	})

	t.Run("ordinary user cannot bypass scoping with WithAllCompanies", func(t *testing.T) {
		ctx := tmsdb.WithAllCompanies(ordinaryUserCtx(companyA))

		var rows []testScopedRecord
		tx := db.WithContext(ctx).Find(&rows)
		require.NoError(t, tx.Error)
		assert.Contains(t, tx.Statement.SQL.String(), `"test_scoped_records".company_id =`)
	})
}

// --- Lightweight in-memory SQL driver for testing audit mode without external DB ---

type auditTestRow struct {
	id        string
	companyID *string
	isSystem  bool
}

type auditStubStore struct {
	mu       sync.Mutex
	scoped   []auditTestRow
	shared   []auditTestRow
	executed []string
}

type auditStubDriver struct {
	store *auditStubStore
}

func (d *auditStubDriver) Open(string) (driver.Conn, error) {
	return &auditStubConn{store: d.store}, nil
}

type auditStubConn struct {
	store *auditStubStore
}

func (c *auditStubConn) Prepare(string) (driver.Stmt, error) { return nil, fmt.Errorf("unsupported") }
func (c *auditStubConn) Close() error                        { return nil }
func (c *auditStubConn) Begin() (driver.Tx, error)           { return &auditStubTx{}, nil }

type auditStubTx struct{}

func (auditStubTx) Commit() error   { return nil }
func (auditStubTx) Rollback() error { return nil }

func (c *auditStubConn) ExecContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	c.store.mu.Lock()
	c.store.executed = append(c.store.executed, query)
	c.store.mu.Unlock()
	return driver.RowsAffected(1), nil
}

func (c *auditStubConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	c.store.mu.Lock()
	defer c.store.mu.Unlock()
	c.store.executed = append(c.store.executed, query)

	isShared := strings.Contains(query, "test_shared_records")
	rows := c.store.scoped
	if isShared {
		rows = c.store.shared
	}

	// Probe query: SELECT 1 FROM ... WHERE ... company_id IS DISTINCT FROM ... LIMIT 1
	if strings.Contains(query, "SELECT 1 FROM") {
		matched := matchProbe(rows, query, args, isShared)
		if matched {
			return &auditStubRows{cols: []string{"1"}, data: [][]driver.Value{{int64(1)}}}, nil
		}
		return &auditStubRows{cols: []string{"1"}}, nil
	}

	// Normal SELECT: return all rows matching optional id arg (or all rows if no id filter).
	var filtered []auditTestRow
	if strings.Contains(query, "id =") && len(args) > 0 {
		targetID := fmt.Sprint(args[0].Value)
		for _, r := range rows {
			if r.id == targetID {
				filtered = append(filtered, r)
			}
		}
	} else {
		filtered = rows
	}

	if isShared {
		data := make([][]driver.Value, 0, len(filtered))
		for _, r := range filtered {
			var cid interface{}
			if r.companyID != nil {
				cid = *r.companyID
			}
			data = append(data, []driver.Value{r.id, cid, r.isSystem})
		}
		return &auditStubRows{cols: []string{"id", "company_id", "is_system"}, data: data}, nil
	}

	data := make([][]driver.Value, 0, len(filtered))
	for _, r := range filtered {
		var cid interface{}
		if r.companyID != nil {
			cid = *r.companyID
		}
		data = append(data, []driver.Value{r.id, cid})
	}
	return &auditStubRows{cols: []string{"id", "company_id"}, data: data}, nil
}

func matchProbe(rows []auditTestRow, query string, args []driver.NamedValue, isShared bool) bool {
	if len(args) == 0 {
		return false
	}
	var targetID, actorCompany string
	if strings.Contains(query, "id =") && len(args) >= 2 {
		targetID = fmt.Sprint(args[0].Value)
		actorCompany = fmt.Sprint(args[1].Value)
	} else {
		actorCompany = fmt.Sprint(args[0].Value)
	}
	allowSystem := isShared && strings.Contains(query, "is_system IS NOT TRUE")

	for _, r := range rows {
		if targetID != "" && r.id != targetID {
			continue
		}
		if allowSystem && r.isSystem {
			continue
		}
		if r.companyID == nil || *r.companyID != actorCompany {
			return true
		}
	}
	return false
}

type auditStubRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *auditStubRows) Columns() []string { return r.cols }
func (r *auditStubRows) Close() error      { return nil }
func (r *auditStubRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

var stubDriverSeq int
var stubDriverMu sync.Mutex

func newAuditStubDB(t *testing.T, store *auditStubStore, buf *bytes.Buffer, mode tmsdb.SuperAdminScopeMode) *gorm.DB {
	t.Helper()
	stubDriverMu.Lock()
	stubDriverSeq++
	name := fmt.Sprintf("audit_stub_pg_%d", stubDriverSeq)
	stubDriverMu.Unlock()

	sql.Register(name, &auditStubDriver{store: store})
	sqlDB, err := sql.Open(name, "")
	require.NoError(t, err)
	t.Cleanup(func() { _ = sqlDB.Close() })

	db, err := gorm.Open(postgres.New(postgres.Config{
		Conn:                 sqlDB,
		PreferSimpleProtocol: true,
	}), &gorm.Config{
		Logger: logger.Discard,
	})
	require.NoError(t, err)

	log := slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	require.NoError(t, db.Use(&tmsdb.TenantScopePlugin{
		ServiceName:         "tms-test-svc",
		SuperAdminScopeMode: mode,
		Logger:              log,
	}))
	return db
}

func parseLogLines(t *testing.T, buf *bytes.Buffer) []map[string]interface{} {
	t.Helper()
	var entries []map[string]interface{}
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var m map[string]interface{}
		require.NoError(t, json.Unmarshal([]byte(line), &m))
		entries = append(entries, m)
	}
	return entries
}

func TestTenantScopePlugin_SuperAdminAuditMode(t *testing.T) {
	companyA := uuid.New()
	companyB := uuid.New()
	aStr := companyA.String()
	bStr := companyB.String()

	recA := uuid.New()
	recB := uuid.New()
	sharedA := uuid.New()
	sharedB := uuid.New()
	sharedSys := uuid.New()

	store := &auditStubStore{
		scoped: []auditTestRow{
			{id: recA.String(), companyID: &aStr},
			{id: recB.String(), companyID: &bStr},
		},
		shared: []auditTestRow{
			{id: sharedA.String(), companyID: &aStr, isSystem: false},
			{id: sharedB.String(), companyID: &bStr, isSystem: false},
			{id: sharedSys.String(), companyID: nil, isSystem: true},
		},
	}

	var logBuf bytes.Buffer
	db := newAuditStubDB(t, store, &logBuf, tmsdb.SuperAdminScopeAudit)
	ctxA := superAdminCtx(&companyA)

	t.Run("read own company row produces no warning", func(t *testing.T) {
		logBuf.Reset()
		var rows []testScopedRecord
		require.NoError(t, db.WithContext(ctxA).Where("id = ?", recA).Find(&rows).Error)
		require.Len(t, rows, 1)
		assert.Empty(t, parseLogLines(t, &logBuf))
	})

	t.Run("read other company row logs service, table, operation and no values", func(t *testing.T) {
		logBuf.Reset()
		var rows []testScopedRecord
		require.NoError(t, db.WithContext(ctxA).Where("id = ?", recB).Find(&rows).Error)
		require.Len(t, rows, 1, "audit mode must not alter query results")

		entries := parseLogLines(t, &logBuf)
		require.Len(t, entries, 1)
		assert.Equal(t, "tms-test-svc", entries[0]["service"])
		assert.Equal(t, "test_scoped_records", entries[0]["table"])
		assert.Equal(t, "query", entries[0]["operation"])
		raw := logBuf.String()
		assert.NotContains(t, raw, companyA.String(), "must not log company IDs")
		assert.NotContains(t, raw, companyB.String(), "must not log company IDs")
		assert.NotContains(t, raw, recB.String(), "must not log row IDs")
	})

	t.Run("read shared system row produces no warning", func(t *testing.T) {
		logBuf.Reset()
		var rows []testSharedRecord
		require.NoError(t, db.WithContext(ctxA).Where("id = ?", sharedSys).Find(&rows).Error)
		require.Len(t, rows, 1)
		assert.Empty(t, parseLogLines(t, &logBuf))
	})

	t.Run("read shared other company row logs warning", func(t *testing.T) {
		logBuf.Reset()
		var rows []testSharedRecord
		require.NoError(t, db.WithContext(ctxA).Where("id = ?", sharedB).Find(&rows).Error)
		require.Len(t, rows, 1)

		entries := parseLogLines(t, &logBuf)
		require.Len(t, entries, 1)
		assert.Equal(t, "test_shared_records", entries[0]["table"])
		assert.Equal(t, "query", entries[0]["operation"])
	})

	t.Run("update own company row produces no warning", func(t *testing.T) {
		logBuf.Reset()
		require.NoError(t, db.WithContext(ctxA).Model(&testScopedRecord{}).Where("id = ?", recA).Update("company_id", companyA).Error)
		assert.Empty(t, parseLogLines(t, &logBuf))
	})

	t.Run("update other company row logs warning without blocking", func(t *testing.T) {
		logBuf.Reset()
		require.NoError(t, db.WithContext(ctxA).Model(&testScopedRecord{}).Where("id = ?", recB).Update("company_id", companyB).Error)

		entries := parseLogLines(t, &logBuf)
		require.Len(t, entries, 1)
		assert.Equal(t, "tms-test-svc", entries[0]["service"])
		assert.Equal(t, "test_scoped_records", entries[0]["table"])
		assert.Equal(t, "update", entries[0]["operation"])
		assert.NotContains(t, logBuf.String(), recB.String())
	})

	t.Run("update other company row via model PK logs warning", func(t *testing.T) {
		logBuf.Reset()
		require.NoError(t, db.WithContext(ctxA).Model(&testScopedRecord{ID: recB}).Update("company_id", companyB).Error)

		entries := parseLogLines(t, &logBuf)
		require.Len(t, entries, 1)
		assert.Equal(t, "update", entries[0]["operation"])
	})

	t.Run("delete own company row produces no warning", func(t *testing.T) {
		logBuf.Reset()
		require.NoError(t, db.WithContext(ctxA).Where("id = ?", recA).Delete(&testScopedRecord{}).Error)
		assert.Empty(t, parseLogLines(t, &logBuf))
	})

	t.Run("delete other company row logs warning without blocking", func(t *testing.T) {
		logBuf.Reset()
		require.NoError(t, db.WithContext(ctxA).Where("id = ?", recB).Delete(&testScopedRecord{}).Error)

		entries := parseLogLines(t, &logBuf)
		require.Len(t, entries, 1)
		assert.Equal(t, "tms-test-svc", entries[0]["service"])
		assert.Equal(t, "test_scoped_records", entries[0]["table"])
		assert.Equal(t, "delete", entries[0]["operation"])
	})

	t.Run("WithAllCompanies suppresses audit warning", func(t *testing.T) {
		logBuf.Reset()
		allCtx := tmsdb.WithAllCompanies(ctxA)
		var rows []testScopedRecord
		require.NoError(t, db.WithContext(allCtx).Where("id = ?", recB).Find(&rows).Error)
		require.NoError(t, db.WithContext(allCtx).Where("id = ?", recB).Delete(&testScopedRecord{}).Error)
		assert.Empty(t, parseLogLines(t, &logBuf))
	})

	t.Run("super admin without company in sign-in produces no warning", func(t *testing.T) {
		logBuf.Reset()
		noCompanyCtx := superAdminCtx(nil)
		var rows []testScopedRecord
		require.NoError(t, db.WithContext(noCompanyCtx).Where("id = ?", recB).Find(&rows).Error)
		require.NoError(t, db.WithContext(noCompanyCtx).Where("id = ?", recB).Delete(&testScopedRecord{}).Error)
		assert.Empty(t, parseLogLines(t, &logBuf))
	})
}

// TestTenantScopePlugin_SuperAdminRealPostgres verifies two-company read,
// update, and delete behaviour against a real PostgreSQL instance when
// TEST_DATABASE_URL is set.
func TestTenantScopePlugin_SuperAdminRealPostgres(t *testing.T) {
	dsn := os.Getenv("TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("TEST_DATABASE_URL not set; skipping real Postgres integration test")
	}

	openWithMode := func(mode tmsdb.SuperAdminScopeMode, buf *bytes.Buffer) *gorm.DB {
		db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard})
		require.NoError(t, err)
		log := slog.New(slog.NewJSONHandler(buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
		require.NoError(t, db.Use(&tmsdb.TenantScopePlugin{
			ServiceName:         "pg-test",
			SuperAdminScopeMode: mode,
			Logger:              log,
		}))
		return db
	}

	var auditBuf bytes.Buffer
	auditDB := openWithMode(tmsdb.SuperAdminScopeAudit, &auditBuf)
	require.NoError(t, auditDB.Exec(`
		CREATE TEMP TABLE test_scoped_records (
			id uuid PRIMARY KEY,
			company_id uuid NOT NULL
		)
	`).Error)

	companyA := uuid.New()
	companyB := uuid.New()
	idA := uuid.New()
	idB := uuid.New()

	require.NoError(t, auditDB.Exec(`INSERT INTO test_scoped_records (id, company_id) VALUES (?, ?), (?, ?)`, idA, companyA, idB, companyB).Error)

	ctxA := superAdminCtx(&companyA)

	// Audit mode: read, update, delete on Company B log warnings without changing behavior.
	var got testScopedRecord
	require.NoError(t, auditDB.WithContext(ctxA).Where("id = ?", idB).First(&got).Error)
	assert.Equal(t, idB, got.ID)
	require.Len(t, parseLogLines(t, &auditBuf), 1)

	auditBuf.Reset()
	res := auditDB.WithContext(ctxA).Model(&testScopedRecord{}).Where("id = ?", idB).Update("company_id", companyB)
	require.NoError(t, res.Error)
	assert.Equal(t, int64(1), res.RowsAffected)
	require.Len(t, parseLogLines(t, &auditBuf), 1)

	auditBuf.Reset()
	res = auditDB.WithContext(ctxA).Where("id = ?", idB).Delete(&testScopedRecord{})
	require.NoError(t, res.Error)
	assert.Equal(t, int64(1), res.RowsAffected)
	require.Len(t, parseLogLines(t, &auditBuf), 1)

	// Re-insert B and verify enforce mode blocks cross-company read/update/delete.
	var enforceBuf bytes.Buffer
	enforceDB := openWithMode(tmsdb.SuperAdminScopeEnforce, &enforceBuf)
	require.NoError(t, enforceDB.Exec(`
		CREATE TEMP TABLE test_scoped_records (
			id uuid PRIMARY KEY,
			company_id uuid NOT NULL
		)
	`).Error)
	require.NoError(t, enforceDB.Exec(`INSERT INTO test_scoped_records (id, company_id) VALUES (?, ?), (?, ?)`, idA, companyA, idB, companyB).Error)

	var list []testScopedRecord
	require.NoError(t, enforceDB.WithContext(ctxA).Find(&list).Error)
	require.Len(t, list, 1)
	assert.Equal(t, idA, list[0].ID)

	res = enforceDB.WithContext(ctxA).Model(&testScopedRecord{}).Where("id = ?", idB).Update("company_id", companyA)
	require.NoError(t, res.Error)
	assert.Equal(t, int64(0), res.RowsAffected)

	res = enforceDB.WithContext(ctxA).Where("id = ?", idB).Delete(&testScopedRecord{})
	require.NoError(t, res.Error)
	assert.Equal(t, int64(0), res.RowsAffected)

	// Super admin without company sees both rows even in enforce mode.
	var allRows []testScopedRecord
	require.NoError(t, enforceDB.WithContext(superAdminCtx(nil)).Find(&allRows).Error)
	assert.Len(t, allRows, 2)
}

// --- Benchmarks proving negligible overhead (DEV-6432 AC 1) ---

func BenchmarkTenantScopePlugin_OrdinaryUser_AuditMode(b *testing.B) {
	db, err := gorm.Open(postgres.New(postgres.Config{
		Conn:                 noopConnPool{},
		PreferSimpleProtocol: true,
	}), &gorm.Config{DryRun: true, Logger: logger.Discard})
	if err != nil {
		b.Fatal(err)
	}
	if err := db.Use(&tmsdb.TenantScopePlugin{
		ServiceName:         "bench",
		SuperAdminScopeMode: tmsdb.SuperAdminScopeAudit,
	}); err != nil {
		b.Fatal(err)
	}

	companyID := uuid.New()
	ctx := ordinaryUserCtx(companyID)
	var rows []testScopedRecord

	// Warm type cache.
	_ = db.WithContext(ctx).Find(&rows)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = db.WithContext(ctx).Find(&rows)
	}
}

func BenchmarkTenantScopePlugin_OrdinaryUser_OffMode(b *testing.B) {
	db, err := gorm.Open(postgres.New(postgres.Config{
		Conn:                 noopConnPool{},
		PreferSimpleProtocol: true,
	}), &gorm.Config{DryRun: true, Logger: logger.Discard})
	if err != nil {
		b.Fatal(err)
	}
	if err := db.Use(&tmsdb.TenantScopePlugin{
		ServiceName:         "bench",
		SuperAdminScopeMode: tmsdb.SuperAdminScopeOff,
	}); err != nil {
		b.Fatal(err)
	}

	companyID := uuid.New()
	ctx := ordinaryUserCtx(companyID)
	var rows []testScopedRecord

	_ = db.WithContext(ctx).Find(&rows)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = db.WithContext(ctx).Find(&rows)
	}
}

func BenchmarkTenantScopePlugin_SuperAdmin_AuditMode_OwnCompany(b *testing.B) {
	companyA := uuid.New()
	aStr := companyA.String()
	recA := uuid.New()

	store := &auditStubStore{
		scoped: []auditTestRow{{id: recA.String(), companyID: &aStr}},
	}
	stubDriverMu.Lock()
	stubDriverSeq++
	name := fmt.Sprintf("audit_stub_bench_%d", stubDriverSeq)
	stubDriverMu.Unlock()

	sql.Register(name, &auditStubDriver{store: store})
	sqlDB, err := sql.Open(name, "")
	if err != nil {
		b.Fatal(err)
	}
	defer sqlDB.Close()

	db, err := gorm.Open(postgres.New(postgres.Config{
		Conn:                 sqlDB,
		PreferSimpleProtocol: true,
	}), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		b.Fatal(err)
	}
	if err := db.Use(&tmsdb.TenantScopePlugin{
		ServiceName:         "bench",
		SuperAdminScopeMode: tmsdb.SuperAdminScopeAudit,
		Logger:              slog.New(slog.NewTextHandler(io.Discard, nil)),
	}); err != nil {
		b.Fatal(err)
	}

	ctx := superAdminCtx(&companyA)
	var rows []testScopedRecord
	_ = db.WithContext(ctx).Where("id = ?", recA).Find(&rows)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		rows = rows[:0]
		_ = db.WithContext(ctx).Where("id = ?", recA).Find(&rows)
	}
}
