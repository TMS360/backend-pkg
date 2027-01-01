package tests

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/TMS360/backend-pkg/client/postgresql"
	"github.com/TMS360/backend-pkg/config"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func dev6897BaseCfg() config.PostgresSQLConfig {
	return config.PostgresSQLConfig{
		Host:     "postgres.railway.internal",
		Port:     "5432",
		DBName:   "load",
		User:     "postgres",
		Password: "s3cret-pass",
		SSLMode:  "disable",
		TimeZone: "UTC",
	}
}

func TestDEV6897_ResolveStatementTimeout(t *testing.T) {
	tests := []struct {
		name    string
		raw     string
		want    time.Duration
		wantErr bool
	}{
		{name: "empty defaults to 30s", raw: "", want: 30 * time.Second},
		{name: "whitespace defaults to 30s", raw: "   ", want: 30 * time.Second},
		{name: "zero string disables", raw: "0", want: 0},
		{name: "0s disables", raw: "0s", want: 0},
		{name: "0ms disables", raw: "0ms", want: 0},
		{name: "off disables", raw: "off", want: 0},
		{name: "OFF case-insensitive disables", raw: "OFF", want: 0},
		{name: "none disables", raw: "none", want: 0},
		{name: "disabled disables", raw: "disabled", want: 0},
		{name: "duration seconds", raw: "45s", want: 45 * time.Second},
		{name: "duration milliseconds", raw: "1500ms", want: 1500 * time.Millisecond},
		{name: "integer milliseconds", raw: "30000", want: 30 * time.Second},
		{name: "sub-millisecond clamps to 1ms", raw: "500us", want: time.Millisecond},
		{name: "negative duration fails", raw: "-5s", wantErr: true},
		{name: "negative integer fails", raw: "-100", wantErr: true},
		{name: "invalid string fails", raw: "forever", wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := postgresql.ResolveStatementTimeout(tc.raw)
			if tc.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tc.want, got)
		})
	}
}

func TestDEV6897_AppDSN_DefaultAndOverrideAndOff(t *testing.T) {
	t.Run("default sends statement_timeout=30000 as Postgres runtime parameter", func(t *testing.T) {
		dsn, err := postgresql.AppDSN(dev6897BaseCfg())
		require.NoError(t, err)

		pgxCfg, err := pgx.ParseConfig(dsn)
		require.NoError(t, err)
		assert.Equal(t, "30000", pgxCfg.RuntimeParams["statement_timeout"])
		assert.Equal(t, 5*time.Second, pgxCfg.ConnectTimeout)
	})

	t.Run("custom duration overrides default", func(t *testing.T) {
		cfg := dev6897BaseCfg()
		cfg.StatementTimeout = "15s"

		dsn, err := postgresql.AppDSN(cfg)
		require.NoError(t, err)

		pgxCfg, err := pgx.ParseConfig(dsn)
		require.NoError(t, err)
		assert.Equal(t, "15000", pgxCfg.RuntimeParams["statement_timeout"])
	})

	t.Run("zero disables statement_timeout in DSN", func(t *testing.T) {
		cfg := dev6897BaseCfg()
		cfg.StatementTimeout = "0"

		dsn, err := postgresql.AppDSN(cfg)
		require.NoError(t, err)

		pgxCfg, err := pgx.ParseConfig(dsn)
		require.NoError(t, err)
		_, exists := pgxCfg.RuntimeParams["statement_timeout"]
		assert.False(t, exists, "statement_timeout must be omitted when disabled")
	})

	t.Run("DirectDSN for migrations never carries statement_timeout", func(t *testing.T) {
		cfg := dev6897BaseCfg()
		cfg.PoolHost = "pgbouncer.railway.internal"
		cfg.PoolPort = "6432"
		cfg.StatementTimeout = "10s"

		dsn := postgresql.DirectDSN(cfg)
		pgxCfg, err := pgx.ParseConfig(dsn)
		require.NoError(t, err)
		assert.Equal(t, "postgres.railway.internal", pgxCfg.Host)
		assert.Equal(t, uint16(5432), pgxCfg.Port)
		_, exists := pgxCfg.RuntimeParams["statement_timeout"]
		assert.False(t, exists, "migration DSN must not carry statement_timeout")
	})
}

func TestDEV6897_EnvVarMapsWithoutServiceBind(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)

	t.Setenv("DB_STATEMENT_TIMEOUT", "45s")
	config.MapConfig()

	var cfg config.Config
	require.NoError(t, viper.Unmarshal(&cfg))
	assert.Equal(t, "45s", cfg.PostgresSQLConfig.StatementTimeout)
}

func TestDEV6897_IsStatementTimeoutError(t *testing.T) {
	timeoutErr := &pgconn.PgError{
		Code:    "57014",
		Message: "canceling statement due to statement timeout",
	}
	assert.True(t, postgresql.IsStatementTimeoutError(timeoutErr))
	assert.True(t, postgresql.IsStatementTimeoutError(fmt.Errorf("query loads: %w", timeoutErr)))

	userCancelErr := &pgconn.PgError{
		Code:    "57014",
		Message: "canceling statement due to user request",
	}
	assert.False(t, postgresql.IsStatementTimeoutError(userCancelErr))

	otherPgErr := &pgconn.PgError{Code: "23505", Message: "duplicate key"}
	assert.False(t, postgresql.IsStatementTimeoutError(otherPgErr))
	assert.False(t, postgresql.IsStatementTimeoutError(nil))
}

func TestDEV6897_StatementTimeoutCapturedToBugsinkWithServiceName(t *testing.T) {
	events := sentrySpy5020(t)

	var logBuf bytes.Buffer
	l := postgresql.NewRedactedGormLogger(&logBuf)
	timeoutErr := &pgconn.PgError{
		Code:    "57014",
		Message: "canceling statement due to statement timeout",
	}
	l.Trace(context.Background(), time.Now().Add(-30*time.Second), func() (string, int64) {
		return "SELECT * FROM loads WHERE id = $1", 0
	}, timeoutErr)

	got := events()
	require.Len(t, got, 1, "statement_timeout must be reported to Bugsink/Sentry")
	ev := got[0]
	assert.Equal(t, "dev5020", ev.Tags["service"], "Bugsink event must carry the service name tag")
	assert.Equal(t, "57014", ev.Tags["sqlstate"], "Bugsink event must carry sqlstate 57014")
	assert.NotEmpty(t, ev.Tags["elapsed_ms"], "Bugsink event must carry elapsed_ms tag")
	require.NotEmpty(t, ev.Exception)
	assert.Contains(t, ev.Exception[0].Value, "postgres statement_timeout: SELECT * FROM loads WHERE id = $1")
}

// Live Postgres tests (AC1, Edge Case 1 lock wait rollback, AC3 migration client).
// Skipped when TEST_DATABASE_URL is unset.
func TestDEV6897_LivePostgres_TimeoutLockWaitAndMigration(t *testing.T) {
	rawURL := os.Getenv("TEST_DATABASE_URL")
	if rawURL == "" {
		t.Skip("set TEST_DATABASE_URL to run live Postgres statement_timeout tests")
	}

	parsed, err := pgx.ParseConfig(rawURL)
	require.NoError(t, err)

	baseCfg := config.PostgresSQLConfig{
		Host:             parsed.Host,
		Port:             fmt.Sprintf("%d", parsed.Port),
		DBName:           parsed.Database,
		User:             parsed.User,
		Password:         parsed.Password,
		SSLMode:          "disable",
		TimeZone:         "UTC",
		StatementTimeout: "200ms",
	}

	// AC1: slow query stops at ~200ms, pool keeps answering other requests.
	db, err := postgresql.NewClient(baseCfg)
	require.NoError(t, err)
	sqlDB, err := db.DB()
	require.NoError(t, err)
	defer sqlDB.Close()

	start := time.Now()
	err = db.Exec("SELECT pg_sleep(2)").Error
	elapsed := time.Since(start)
	require.Error(t, err)
	assert.True(t, postgresql.IsStatementTimeoutError(err), "expected 57014 statement_timeout, got: %v", err)
	assert.Less(t, elapsed, 1500*time.Millisecond, "query must be canceled near 200ms, not after 2s")

	var one int
	require.NoError(t, db.Raw("SELECT 1").Scan(&one).Error)
	assert.Equal(t, 1, one, "service connection must keep answering after a canceled query")

	// Edge Case 1: lock wait also stops at timeout and rolls back work in full.
	tbl := fmt.Sprintf("dev6897_lock_%d", time.Now().UnixNano())
	require.NoError(t, db.Exec(fmt.Sprintf("CREATE TABLE %s (id int primary key, val text)", tbl)).Error)
	t.Cleanup(func() { db.Exec(fmt.Sprintf("DROP TABLE IF EXISTS %s", tbl)) })
	require.NoError(t, db.Exec(fmt.Sprintf("INSERT INTO %s (id, val) VALUES (1, 'orig')", tbl)).Error)

	// Hold a row lock on a separate migration connection (no timeout).
	holderDB, err := postgresql.NewMigrationClient(baseCfg)
	require.NoError(t, err)
	defer holderDB.Close()
	holderTx, err := holderDB.Begin()
	require.NoError(t, err)
	_, err = holderTx.Exec(fmt.Sprintf("SELECT * FROM %s WHERE id = 1 FOR UPDATE", tbl))
	require.NoError(t, err)

	// Transaction on service connection inserts row 2, then blocks on row 1 lock.
	tx := db.Begin()
	require.NoError(t, tx.Error)
	require.NoError(t, tx.Exec(fmt.Sprintf("INSERT INTO %s (id, val) VALUES (2, 'uncommitted')", tbl)).Error)
	lockErr := tx.Exec(fmt.Sprintf("UPDATE %s SET val = 'blocked' WHERE id = 1", tbl)).Error
	require.Error(t, lockErr)
	assert.True(t, postgresql.IsStatementTimeoutError(lockErr), "lock wait must stop with 57014, got: %v", lockErr)
	tx.Rollback()
	require.NoError(t, holderTx.Rollback())

	var count int
	require.NoError(t, db.Raw(fmt.Sprintf("SELECT count(*) FROM %s WHERE id = 2", tbl)).Scan(&count).Error)
	assert.Equal(t, 0, count, "work from timed-out lock-wait transaction must be rolled back in full")

	// AC3: migration client runs with statement_timeout disabled even when cfg has 200ms.
	migDB, err := postgresql.NewMigrationClient(baseCfg)
	require.NoError(t, err)
	defer migDB.Close()
	_, err = migDB.Exec("SELECT pg_sleep(0.4)")
	require.NoError(t, err, "migration connection must finish statements longer than service timeout")
}
