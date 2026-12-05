package tests

import (
	"testing"

	"github.com/TMS360/backend-pkg/client/postgresql"
	"github.com/TMS360/backend-pkg/config"
	"github.com/spf13/viper"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// DEV-5112: optional DB_POOL_HOST / DB_POOL_PORT for app traffic only.
// Database setup and migrations stay on DB_HOST / DB_PORT.

func dev5112BaseCfg() config.PostgresSQLConfig {
	return config.PostgresSQLConfig{
		Host:     "postgres.railway.internal",
		Port:     "5432",
		DBName:   "load",
		User:     "postgres",
		Password: "s3cret-pass",
	}
}

// AC1: with the new settings unset, the app connects exactly as before.
func TestDEV5112_Unset_AppTrafficStaysDirect(t *testing.T) {
	cfg := dev5112BaseCfg()

	app := postgresql.AppEndpoint(cfg)

	assert.Equal(t, postgresql.DirectEndpoint(cfg), app)
	assert.Equal(t, "postgres.railway.internal", app.Host)
	assert.Equal(t, "5432", app.Port)
	assert.False(t, app.Pooled)
}

func TestDEV5112_BlankPoolHost_TreatedAsUnset(t *testing.T) {
	cfg := dev5112BaseCfg()
	cfg.PoolHost = "   "
	cfg.PoolPort = "6432"

	app := postgresql.AppEndpoint(cfg)

	assert.False(t, app.Pooled)
	assert.Equal(t, "postgres.railway.internal", app.Host)
	assert.Equal(t, "5432", app.Port)
}

// AC2: with the settings set, app traffic goes to the pooler while setup and
// migrations keep the direct host.
func TestDEV5112_Set_AppTrafficPooled_SetupStaysDirect(t *testing.T) {
	cfg := dev5112BaseCfg()
	cfg.PoolHost = "pgbouncer.railway.internal"
	cfg.PoolPort = "6432"

	app := postgresql.AppEndpoint(cfg)
	direct := postgresql.DirectEndpoint(cfg)

	assert.True(t, app.Pooled)
	assert.Equal(t, "pgbouncer.railway.internal", app.Host)
	assert.Equal(t, "6432", app.Port)

	assert.False(t, direct.Pooled)
	assert.Equal(t, "postgres.railway.internal", direct.Host)
	assert.Equal(t, "5432", direct.Port)
}

// Edge: DB_POOL_HOST set, DB_POOL_PORT empty -> DB_PORT.
func TestDEV5112_PoolPortEmpty_FallsBackToDBPort(t *testing.T) {
	cfg := dev5112BaseCfg()
	cfg.PoolHost = "pgbouncer.railway.internal"

	app := postgresql.AppEndpoint(cfg)

	assert.True(t, app.Pooled)
	assert.Equal(t, "pgbouncer.railway.internal", app.Host)
	assert.Equal(t, "5432", app.Port)
}

// AC3: the start line names the host in use and never the password.
func TestDEV5112_StartLine_ShowsHostNotPassword(t *testing.T) {
	cfg := dev5112BaseCfg()

	direct := postgresql.AppEndpoint(cfg).String()
	assert.Equal(t, "host=postgres.railway.internal port=5432 via=direct", direct)
	assert.NotContains(t, direct, cfg.Password)

	cfg.PoolHost = "pgbouncer.railway.internal"
	cfg.PoolPort = "6432"
	pooled := postgresql.AppEndpoint(cfg).String()
	assert.Equal(t, "host=pgbouncer.railway.internal port=6432 via=pooler", pooled)
	assert.NotContains(t, pooled, cfg.Password)
}

// The env names DB_POOL_HOST / DB_POOL_PORT reach the config struct through
// the same MapConfig path services use for DB_HOST.
func TestDEV5112_EnvNames_MapToConfig(t *testing.T) {
	viper.Reset()
	t.Cleanup(viper.Reset)

	viper.Set("DB_HOST", "postgres.railway.internal")
	viper.Set("DB_POOL_HOST", "pgbouncer.railway.internal")
	viper.Set("DB_POOL_PORT", "6432")
	config.MapConfig()

	var cfg config.Config
	require.NoError(t, viper.Unmarshal(&cfg))

	assert.Equal(t, "postgres.railway.internal", cfg.PostgresSQLConfig.Host)
	assert.Equal(t, "pgbouncer.railway.internal", cfg.PostgresSQLConfig.PoolHost)
	assert.Equal(t, "6432", cfg.PostgresSQLConfig.PoolPort)
}
