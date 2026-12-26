package tests

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/TMS360/backend-pkg/integrationhealth"
	"github.com/TMS360/backend-pkg/tmsdb"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func dryIntegrationHealthStore(t *testing.T) (*integrationhealth.Store, func() []string) {
	t.Helper()

	db, err := gorm.Open(
		postgres.New(postgres.Config{
			DSN:                  "host=127.0.0.1 port=1 user=dryrun dbname=dryrun sslmode=disable",
			PreferSimpleProtocol: true,
		}),
		&gorm.Config{
			DryRun:                 true,
			DisableAutomaticPing:   true,
			SkipDefaultTransaction: true,
			Logger:                 logger.Discard,
		},
	)
	require.NoError(t, err)

	var captured []string
	record := func(tx *gorm.DB) {
		if sql := tx.Statement.SQL.String(); sql != "" {
			captured = append(captured, tx.Dialector.Explain(sql, tx.Statement.Vars...))
			tx.Statement.SQL.Reset()
		}
	}
	cb := db.Callback()
	require.NoError(t, cb.Raw().After("gorm:raw").Register("dev5970:raw", record))
	require.NoError(t, cb.Row().After("gorm:row").Register("dev5970:row", record))
	require.NoError(t, cb.Query().After("gorm:query").Register("dev5970:query", record))

	tm := tmsdb.NewGormTransactionManager(db, "pkg-test")
	return integrationhealth.NewStore(tm), func() []string {
		out := captured
		captured = nil
		return out
	}
}

func normalizeSQL(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

func TestIntegrationHealth_Store_SQL_RecordSuccess(t *testing.T) {
	store, take := dryIntegrationHealthStore(t)
	companyID := uuid.MustParse("11111111-1111-1111-1111-111111111111")
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	_, err := store.RecordSuccess(context.Background(), companyID, "Samsara", now)
	require.True(t, err == nil || errors.Is(err, gorm.ErrDryRunModeUnsupported), "unexpected error: %v", err)

	sqls := take()
	require.Len(t, sqls, 1)
	sql := normalizeSQL(sqls[0])

	assert.Contains(t, sql, "INSERT INTO company_integration_health")
	assert.Contains(t, sql, "'"+companyID.String()+"'")
	assert.Contains(t, sql, "'samsara'")
	assert.Contains(t, sql, "'CONNECTED'")
	assert.Contains(t, sql, "last_error_message = NULL", "RecordSuccess must clear last_error_message")
	assert.Contains(t, sql, "consecutive_failures = 0")
	assert.Contains(t, sql, "WHEN btrim(company_integration_health.fix_settings_path) <> '' THEN company_integration_health.fix_settings_path ELSE EXCLUDED.fix_settings_path",
		"RecordSuccess must preserve an existing custom fix_settings_path")
}

func TestIntegrationHealth_Store_SQL_RecordFailure(t *testing.T) {
	store, take := dryIntegrationHealthStore(t)
	companyID := uuid.MustParse("22222222-2222-2222-2222-222222222222")
	now := time.Date(2026, 12, 27, 10, 5, 0, 0, time.UTC)

	// Empty explicit fixPath: inserts default on new row, preserves existing custom path on conflict.
	_, _, err := store.RecordFailure(context.Background(), companyID, "relay", http.StatusUnauthorized, "token expired", "", now)
	require.True(t, err == nil || errors.Is(err, gorm.ErrDryRunModeUnsupported), "unexpected error: %v", err)

	sqls := take()
	require.Len(t, sqls, 1)
	sql := normalizeSQL(sqls[0])

	assert.Contains(t, sql, "'NOT_CONNECTED'", "1st failure on never-connected provider must insert NOT_CONNECTED, not CONNECTED")
	assert.Contains(t, sql, "WHEN company_integration_health.status = 'DISABLED' THEN 'DISABLED'",
		"DISABLED must take precedence over threshold so failures never flip DISABLED to DEGRADED/AUTH_EXPIRED")
	assert.Contains(t, sql, "WHEN company_integration_health.consecutive_failures + 1 >= 2 THEN 'AUTH_EXPIRED'")
	assert.Contains(t, sql, "WHEN company_integration_health.status IN ('NOT_CONNECTED', 'DEGRADED', 'AUTH_EXPIRED') THEN company_integration_health.status")
	assert.Contains(t, sql, "COALESCE( NULLIF('', ''), NULLIF(btrim(company_integration_health.fix_settings_path), ''), EXCLUDED.fix_settings_path )",
		"empty fixPath must preserve existing custom fix_settings_path")

	// Explicit custom fixPath overrides existing path.
	_, _, err = store.RecordFailure(context.Background(), companyID, "relay", http.StatusInternalServerError, "timeout", "/settings/integrations/relay", now)
	require.True(t, err == nil || errors.Is(err, gorm.ErrDryRunModeUnsupported), "unexpected error: %v", err)

	sqls = take()
	require.Len(t, sqls, 1)
	sql = normalizeSQL(sqls[0])
	assert.Contains(t, sql, "WHEN company_integration_health.consecutive_failures + 1 >= 2 THEN 'DEGRADED'")
	assert.Contains(t, sql, "NULLIF('/settings/integrations/relay', '')")
}

func TestIntegrationHealth_Store_SQL_ListByCompany(t *testing.T) {
	store, take := dryIntegrationHealthStore(t)
	companyID := uuid.MustParse("33333333-3333-3333-3333-333333333333")

	_, err := store.ListByCompany(context.Background(), companyID)
	require.NoError(t, err)

	sqls := take()
	require.Len(t, sqls, 1)
	sql := normalizeSQL(sqls[0])

	assert.Contains(t, sql, `FROM "company_integration_health"`)
	assert.Contains(t, sql, "company_id = '"+companyID.String()+"'")
	assert.Contains(t, sql, "ORDER BY provider_key ASC")
}

func openTestPostgres(t *testing.T) *gorm.DB {
	t.Helper()
	var dsn string
	for _, key := range []string{"TEST_POSTGRES_DSN", "DATABASE_URL", "TEST_DB_DSN"} {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			dsn = v
			break
		}
	}
	if dsn == "" {
		t.Skip("set TEST_POSTGRES_DSN, DATABASE_URL, or TEST_DB_DSN to run live Postgres integrationhealth.Store tests")
	}
	db, err := gorm.Open(postgres.Open(dsn), &gorm.Config{Logger: logger.Discard})
	require.NoError(t, err)
	return db
}

// TestIntegrationHealth_Store_Postgres_MatchesMemoryModel executes real Postgres
// SQL for RecordSuccess, RecordFailure, and ListByCompany inside an isolated
// transaction with a TEMP table and asserts parity with NextOnSuccess/NextOnFailure.
func TestIntegrationHealth_Store_Postgres_MatchesMemoryModel(t *testing.T) {
	rootDB := openTestPostgres(t)
	tx := rootDB.Begin()
	require.NoError(t, tx.Error)
	defer tx.Rollback()

	require.NoError(t, tx.Exec(`
		CREATE TEMP TABLE company_integration_health (
			company_id UUID NOT NULL,
			provider_key VARCHAR(64) NOT NULL,
			status VARCHAR(32) NOT NULL DEFAULT 'NOT_CONNECTED',
			last_success_at TIMESTAMPTZ,
			last_error_at TIMESTAMPTZ,
			last_error_message TEXT,
			consecutive_failures INTEGER NOT NULL DEFAULT 0,
			fix_settings_path VARCHAR(255) NOT NULL DEFAULT '',
			updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
			PRIMARY KEY (company_id, provider_key)
		) ON COMMIT DROP
	`).Error)

	ctx := context.Background()
	store := integrationhealth.NewStore(tmsdb.NewGormTransactionManager(tx, "pg-test"))
	companyA := uuid.New()
	companyB := uuid.New()
	t0 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	assertParity := func(label string, expected, actual integrationhealth.Health) {
		t.Helper()
		assert.Equal(t, expected.CompanyID, actual.CompanyID, label)
		assert.Equal(t, expected.ProviderKey, actual.ProviderKey, label)
		assert.Equal(t, expected.Status, actual.Status, label)
		assert.Equal(t, expected.ConsecutiveFailures, actual.ConsecutiveFailures, label)
		assert.Equal(t, expected.FixSettingsPath, actual.FixSettingsPath, label)
		if expected.LastErrorMessage == nil {
			assert.Nil(t, actual.LastErrorMessage, label+" last_error_message")
		} else {
			require.NotNil(t, actual.LastErrorMessage, label+" last_error_message")
			assert.Equal(t, *expected.LastErrorMessage, *actual.LastErrorMessage, label+" last_error_message")
		}
		if expected.LastSuccessAt == nil {
			assert.Nil(t, actual.LastSuccessAt, label+" last_success_at")
		} else {
			require.NotNil(t, actual.LastSuccessAt, label+" last_success_at")
			assert.True(t, expected.LastSuccessAt.Equal(*actual.LastSuccessAt), label+" last_success_at")
		}
		if expected.LastErrorAt == nil {
			assert.Nil(t, actual.LastErrorAt, label+" last_error_at")
		} else {
			require.NotNil(t, actual.LastErrorAt, label+" last_error_at")
			assert.True(t, expected.LastErrorAt.Equal(*actual.LastErrorAt), label+" last_error_at")
		}
	}

	// 1. AC-1 + AC-2 + AC-3: success -> 1st fail (custom fixPath) -> 2nd fail (500) -> 3rd fail (empty fixPath) -> recovery.
	mem := integrationhealth.NextOnSuccess(nil, companyA, "samsara", t0)
	got, err := store.RecordSuccess(ctx, companyA, "samsara", t0)
	require.NoError(t, err)
	assertParity("AC-1 RecordSuccess", mem, got)

	mem, memAlert := integrationhealth.NextOnFailure(&mem, companyA, "samsara", http.StatusInternalServerError, "err 1", "/settings/integrations/samsara", t0.Add(time.Minute))
	got, gotAlert, err := store.RecordFailure(ctx, companyA, "samsara", http.StatusInternalServerError, "err 1", "/settings/integrations/samsara", t0.Add(time.Minute))
	require.NoError(t, err)
	assert.Equal(t, memAlert, gotAlert)
	assert.False(t, gotAlert)
	assertParity("AC-2 1st failure", mem, got)

	mem, memAlert = integrationhealth.NextOnFailure(&mem, companyA, "samsara", http.StatusInternalServerError, "err 2", "/settings/integrations/samsara", t0.Add(2*time.Minute))
	got, gotAlert, err = store.RecordFailure(ctx, companyA, "samsara", http.StatusInternalServerError, "err 2", "/settings/integrations/samsara", t0.Add(2*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, memAlert, gotAlert)
	assert.True(t, gotAlert)
	assertParity("AC-2 2nd failure DEGRADED", mem, got)

	mem, memAlert = integrationhealth.NextOnFailure(&mem, companyA, "samsara", http.StatusInternalServerError, "err 3", "", t0.Add(3*time.Minute))
	got, gotAlert, err = store.RecordFailure(ctx, companyA, "samsara", http.StatusInternalServerError, "err 3", "", t0.Add(3*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, memAlert, gotAlert)
	assert.False(t, gotAlert)
	assertParity("AC-2 3rd failure keeps custom fixPath", mem, got)

	mem = integrationhealth.NextOnSuccess(&mem, companyA, "samsara", t0.Add(4*time.Minute))
	got, err = store.RecordSuccess(ctx, companyA, "samsara", t0.Add(4*time.Minute))
	require.NoError(t, err)
	assertParity("AC-3 recovery clears error and keeps custom fixPath", mem, got)

	// 2. 1st failure on never-connected provider stays NOT_CONNECTED; 2nd flips to AUTH_EXPIRED.
	memNC, memNCAlert := integrationhealth.NextOnFailure(nil, companyA, "fiveeld", http.StatusUnauthorized, "bad key", "", t0.Add(5*time.Minute))
	gotNC, gotNCAlert, err := store.RecordFailure(ctx, companyA, "fiveeld", http.StatusUnauthorized, "bad key", "", t0.Add(5*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, memNCAlert, gotNCAlert)
	assert.Equal(t, integrationhealth.StatusNotConnected, gotNC.Status)
	assertParity("NOT_CONNECTED 1st failure", memNC, gotNC)

	memNC, memNCAlert = integrationhealth.NextOnFailure(&memNC, companyA, "fiveeld", http.StatusUnauthorized, "bad key 2", "", t0.Add(6*time.Minute))
	gotNC, gotNCAlert, err = store.RecordFailure(ctx, companyA, "fiveeld", http.StatusUnauthorized, "bad key 2", "", t0.Add(6*time.Minute))
	require.NoError(t, err)
	assert.Equal(t, memNCAlert, gotNCAlert)
	assert.True(t, gotNCAlert)
	assertParity("NOT_CONNECTED 2nd failure AUTH_EXPIRED", memNC, gotNC)

	// 2b. 1st failure on an existing NOT_CONNECTED row (ON CONFLICT path) stays NOT_CONNECTED.
	require.NoError(t, tx.Exec(`
		INSERT INTO company_integration_health (company_id, provider_key, status, consecutive_failures, fix_settings_path, updated_at)
		VALUES (?, 'here', 'NOT_CONNECTED', 0, ?, ?)
	`, companyA, "/settings/integrations?provider=here", t0).Error)
	memExistingNC := integrationhealth.NotConnected(companyA, "here")
	memExistingNC, memExistingNCAlert := integrationhealth.NextOnFailure(&memExistingNC, companyA, "here", http.StatusInternalServerError, "glitch", "", t0.Add(6*time.Minute+30*time.Second))
	gotExistingNC, gotExistingNCAlert, err := store.RecordFailure(ctx, companyA, "here", http.StatusInternalServerError, "glitch", "", t0.Add(6*time.Minute+30*time.Second))
	require.NoError(t, err)
	assert.Equal(t, memExistingNCAlert, gotExistingNCAlert)
	assert.Equal(t, integrationhealth.StatusNotConnected, gotExistingNC.Status)
	assertParity("existing NOT_CONNECTED row 1st failure", memExistingNC, gotExistingNC)

	// 3. Failures on DISABLED stay DISABLED and never emit Bugsink alerts.
	require.NoError(t, tx.Exec(`
		INSERT INTO company_integration_health (company_id, provider_key, status, consecutive_failures, fix_settings_path, updated_at)
		VALUES (?, 'relay', 'DISABLED', 0, '/settings/integrations/relay', ?)
	`, companyA, t0).Error)
	memDis := integrationhealth.Health{
		CompanyID:           companyA,
		ProviderKey:         "relay",
		Status:              integrationhealth.StatusDisabled,
		ConsecutiveFailures: 0,
		FixSettingsPath:     "/settings/integrations/relay",
		UpdatedAt:           t0,
	}
	for i, code := range []int{http.StatusInternalServerError, http.StatusUnauthorized, http.StatusForbidden} {
		at := t0.Add(time.Duration(7+i) * time.Minute)
		var memDisAlert bool
		memDis, memDisAlert = integrationhealth.NextOnFailure(&memDis, companyA, "relay", code, "disabled fail", "", at)
		gotDis, gotDisAlert, err := store.RecordFailure(ctx, companyA, "relay", code, "disabled fail", "", at)
		require.NoError(t, err)
		assert.Equal(t, memDisAlert, gotDisAlert)
		assert.False(t, gotDisAlert)
		assertParity("DISABLED failure", memDis, gotDis)
	}

	// 4. AC-4: ListByCompany tenant isolation and deterministic ordering.
	_, err = store.RecordSuccess(ctx, companyB, "dat", t0.Add(10*time.Minute))
	require.NoError(t, err)

	rowsA, err := store.ListByCompany(ctx, companyA)
	require.NoError(t, err)
	require.Len(t, rowsA, 4)
	assert.Equal(t, []string{"fiveeld", "here", "relay", "samsara"}, []string{rowsA[0].ProviderKey, rowsA[1].ProviderKey, rowsA[2].ProviderKey, rowsA[3].ProviderKey})

	rowsB, err := store.ListByCompany(ctx, companyB)
	require.NoError(t, err)
	require.Len(t, rowsB, 1)
	assert.Equal(t, "dat", rowsB[0].ProviderKey)
	assert.Equal(t, companyB, rowsB[0].CompanyID)
}
