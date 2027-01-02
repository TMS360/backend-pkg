package postgresql

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/TMS360/backend-pkg/config"
	"github.com/TMS360/backend-pkg/response"
	"github.com/TMS360/backend-pkg/tmsdb"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/stdlib"

	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Default Postgres pool sizes. Conservative so N services × pool ≪ Railway
// max_connections; override per-service via POSTGRES_MAX_OPEN_CONNS /
// POSTGRES_MAX_IDLE_CONNS when a service genuinely needs more headroom.
const (
	defaultPostgresMaxOpenConns = 8
	defaultPostgresMaxIdleConns = 2
	// DefaultStatementTimeout is the per-statement execution cap applied to
	// service connections when DB_STATEMENT_TIMEOUT is unset (DEV-6897).
	DefaultStatementTimeout = 30 * time.Second
)

// connDSNOptions are the connection settings appended to every DSN.
//
// connect_timeout only: this driver is pgx, not libpq. pgx does not recognise
// libpq's keepalives / keepalives_idle / keepalives_interval / keepalives_count
// and forwards anything it does not know to the server as a runtime parameter,
// where Postgres answers FATAL: unrecognized configuration parameter. Adding
// them took the whole service down on start — the connection could not be
// opened at all.
//
// pgx already keeps TCP alive through its default dialer (5 minute period);
// what closes the real gap is recycling idle connections faster than the
// network reaps them — see SetConnMaxIdleTime below. Tightening the TCP period
// is possible, but it belongs in the dialer (net.Dialer.KeepAlive via
// pgx.ConnConfig.DialFunc), not in the DSN.
const connDSNOptions = "connect_timeout=5"

type Client struct {
}

// Endpoint is the host and port a connection is opened to. It never carries
// the password, so String is safe to log.
type Endpoint struct {
	Host   string
	Port   string
	Pooled bool
}

func (e Endpoint) String() string {
	via := "direct"
	if e.Pooled {
		via = "pooler"
	}
	return fmt.Sprintf("host=%s port=%s via=%s", e.Host, e.Port, via)
}

// DirectEndpoint is DB_HOST / DB_PORT. Database setup (EnsureDatabase) always
// uses it, and so do the goose migrations each service runs before deploy.
func DirectEndpoint(cfg config.PostgresSQLConfig) Endpoint {
	return Endpoint{Host: cfg.Host, Port: cfg.Port}
}

// AppEndpoint is where the app's request traffic goes: DB_POOL_HOST when set
// (with DB_POOL_PORT, or DB_PORT when that is empty), otherwise the direct
// endpoint. Only transaction-safe traffic may use the pooler.
func AppEndpoint(cfg config.PostgresSQLConfig) Endpoint {
	host := strings.TrimSpace(cfg.PoolHost)
	if host == "" {
		return DirectEndpoint(cfg)
	}
	port := strings.TrimSpace(cfg.PoolPort)
	if port == "" {
		port = cfg.Port
	}
	return Endpoint{Host: host, Port: port, Pooled: true}
}

func EnsureDatabase(cfg config.PostgresSQLConfig) error {
	direct := DirectEndpoint(cfg)
	initialDSN := fmt.Sprintf("host=%s user=%s password=%s dbname=postgres port=%s sslmode=%s TimeZone=%s",
		direct.Host, cfg.User, cfg.Password, direct.Port, cfg.SSLMode, cfg.TimeZone)

	db, err := openGorm(initialDSN)
	if err != nil {
		return fmt.Errorf("failed to connect to postgres database: %w", err)
	}

	var exists bool
	if err := db.Raw("SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = ?)", cfg.DBName).Scan(&exists).Error; err != nil {
		return fmt.Errorf("failed to check database %s existence: %w", cfg.DBName, err)
	}

	if !exists {
		if err := db.Exec(fmt.Sprintf("CREATE DATABASE \"%s\"", cfg.DBName)).Error; err != nil {
			return fmt.Errorf("failed to create database %s: %w", cfg.DBName, err)
		}
		log.Printf("Database %s created successfully", cfg.DBName)
	} else {
		log.Printf("Database %s already exists", cfg.DBName)
	}

	if sqlDB, err := db.DB(); err == nil {
		_ = sqlDB.Close()
	}
	return nil
}

// ResolveStatementTimeout parses cfg.StatementTimeout into a duration for
// PostgreSQL's statement_timeout runtime parameter (DEV-6897).
//
//   - "" (unset)                              -> DefaultStatementTimeout (30s)
//   - "0", "0s", "0ms", "off", "none", "disabled" -> 0 (limit disabled)
//   - non-negative integer (e.g. "30000")     -> milliseconds
//   - Go duration (e.g. "30s", "500ms")       -> parsed duration
//
// Sub-millisecond positive durations clamp to 1ms so they never silently turn
// into 0 (unlimited). Negative or invalid values return an error.
func ResolveStatementTimeout(raw string) (time.Duration, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return DefaultStatementTimeout, nil
	}
	switch strings.ToLower(s) {
	case "0", "off", "none", "disabled":
		return 0, nil
	}
	if ms, err := strconv.ParseInt(s, 10, 64); err == nil {
		if ms < 0 {
			return 0, fmt.Errorf("invalid DB_STATEMENT_TIMEOUT %q: must be >= 0", raw)
		}
		return time.Duration(ms) * time.Millisecond, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, fmt.Errorf("invalid DB_STATEMENT_TIMEOUT %q: %w", raw, err)
	}
	if d < 0 {
		return 0, fmt.Errorf("invalid DB_STATEMENT_TIMEOUT %q: must be >= 0", raw)
	}
	if d > 0 && d < time.Millisecond {
		return time.Millisecond, nil
	}
	return d, nil
}

// AppDSN builds the DSN for normal service traffic: AppEndpoint plus
// connDSNOptions and, when ResolveStatementTimeout > 0, the Postgres runtime
// parameter statement_timeout in milliseconds (DEV-6897).
func AppDSN(cfg config.PostgresSQLConfig) (string, error) {
	timeout, err := ResolveStatementTimeout(cfg.StatementTimeout)
	if err != nil {
		return "", err
	}
	app := AppEndpoint(cfg)
	dsn := fmt.Sprintf("host=%s user=%s password=%s dbname=%s port=%s sslmode=%s TimeZone=%s %s",
		app.Host, cfg.User, cfg.Password, cfg.DBName, app.Port, cfg.SSLMode, cfg.TimeZone, connDSNOptions)
	if timeout > 0 {
		dsn = fmt.Sprintf("%s statement_timeout=%d", dsn, timeout.Milliseconds())
	}
	return dsn, nil
}

// DirectDSN builds a direct (non-pooled) DSN without statement_timeout for
// schema migrations and maintenance commands (DEV-6897).
func DirectDSN(cfg config.PostgresSQLConfig) string {
	direct := DirectEndpoint(cfg)
	return fmt.Sprintf("host=%s user=%s password=%s dbname=%s port=%s sslmode=%s TimeZone=%s %s",
		direct.Host, cfg.User, cfg.Password, cfg.DBName, direct.Port, cfg.SSLMode, cfg.TimeZone, connDSNOptions)
}

// NewMigrationClient opens a direct PostgreSQL *sql.DB connection with
// statement_timeout disabled so long-running schema migrations are never cut
// short by the service query limit (DEV-6897). Caller must close the returned
// *sql.DB when migrations finish.
func NewMigrationClient(cfg config.PostgresSQLConfig) (*sql.DB, error) {
	pgxCfg, err := pgx.ParseConfig(DirectDSN(cfg))
	if err != nil {
		return nil, fmt.Errorf("parse migration postgres dsn: %w", err)
	}
	pgxCfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	return stdlib.OpenDB(*pgxCfg), nil
}

func formatStatementTimeout(d time.Duration) string {
	if d <= 0 {
		return "off"
	}
	return d.String()
}

func NewClient(cfg config.PostgresSQLConfig) (*gorm.DB, error) {
	if err := EnsureDatabase(cfg); err != nil {
		log.Fatalf("%v", err)
	}

	timeout, err := ResolveStatementTimeout(cfg.StatementTimeout)
	if err != nil {
		log.Fatalf("%v", err)
	}
	dsn, err := AppDSN(cfg)
	if err != nil {
		log.Fatalf("%v", err)
	}
	app := AppEndpoint(cfg)
	log.Printf("postgres app traffic: %s statement_timeout=%s", app, formatStatementTimeout(timeout))

	db, err := openGorm(dsn)
	if err != nil {
		log.Fatalf("failed to connect database: %v", err)
	}

	superAdminMode, err := tmsdb.ParseSuperAdminScopeMode(cfg.SuperAdminScopeMode)
	if err != nil {
		log.Fatalf("%v", err)
	}
	serviceName := strings.TrimSpace(cfg.ServiceName)
	if serviceName == "" {
		serviceName = cfg.DBName
	}

	if err := db.Use(&tmsdb.TenantScopePlugin{
		ServiceName:         serviceName,
		SuperAdminScopeMode: superAdminMode,
	}); err != nil {
		return nil, fmt.Errorf("failed to register tenant scope plugin: %w", err)
	}

	if sqlDB, err := db.DB(); err == nil {
		maxOpen := cfg.MaxOpenConns
		if maxOpen <= 0 {
			maxOpen = defaultPostgresMaxOpenConns
		}
		maxIdle := cfg.MaxIdleConns
		if maxIdle <= 0 {
			maxIdle = defaultPostgresMaxIdleConns
		}
		if maxIdle > maxOpen {
			maxIdle = maxOpen
		}
		sqlDB.SetMaxOpenConns(maxOpen)
		sqlDB.SetMaxIdleConns(maxIdle)
		// Shorter than the idle window a private network will silently reap.
		// Five minutes was long enough for a connection to die in the pool and
		// be handed out afterwards; a minute keeps the pool warm without
		// keeping corpses in it.
		sqlDB.SetConnMaxIdleTime(time.Minute)
		sqlDB.SetConnMaxLifetime(30 * time.Minute)
		log.Printf("postgres pool: max_open=%d max_idle=%d", maxOpen, maxIdle)
	}

	return db, nil
}

// openGorm is the only place the pgx protocol is chosen. EnsureDatabase and
// NewClient both use it. Simple protocol turns off pgx's prepared-statement
// cache, so an ALTER during deploy cannot return 0A000 from a stale plan.
// The check for that lives in postgresql_test.go.
//
// The pool is ours because gorm skips AfterConnect when Conn is set. That
// hook keeps the timestamp ScanLocation gorm would have taken from the DSN
// time zone, and scans timestamptz as UTC. Text "+00" on a UTC host otherwise
// comes back as time.Local, and reflect.DeepEqual then rejects the same
// instant built with time.UTC (DEV-2586).
func openGorm(dsn string) (*gorm.DB, error) {
	// The DSN carries the database password. It used to be printed here on
	// every start, which put the credential in the logs of every service.
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse postgres dsn: %w", err)
	}
	cfg.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol

	sqlDB := stdlib.OpenDB(*cfg, stdlib.OptionAfterConnect(func(ctx context.Context, conn *pgx.Conn) error {
		return registerTimeCodecs(conn.TypeMap(), sessionTimeZone(cfg))
	}))
	return gorm.Open(postgres.New(postgres.Config{Conn: sqlDB}), &gorm.Config{Logger: newGormLogger(os.Stdout)})
}

// newGormLogger keeps gorm's SQL echo for real errors and slow queries only.
// gorm's default printed every "record not found" with its SQL and colour
// codes; a 5-minute worker over every company then went past Railway's
// 500 lines/sec and Railway dropped the rest, real errors included (DEV-3338).
// The echo carries no values (DEV-4280): see NewRedactedGormLogger.
func newGormLogger(w io.Writer) logger.Interface {
	return NewRedactedGormLogger(w)
}

func sessionTimeZone(cfg *pgx.ConnConfig) string {
	for _, key := range []string{"TimeZone", "timezone", "time_zone"} {
		if v := cfg.RuntimeParams[key]; v != "" {
			return v
		}
	}
	return ""
}

func registerTimeCodecs(m *pgtype.Map, tz string) error {
	if tz != "" {
		loc, err := time.LoadLocation(tz)
		if err != nil {
			return err
		}
		m.RegisterType(&pgtype.Type{
			Name:  "timestamp",
			OID:   pgtype.TimestampOID,
			Codec: &pgtype.TimestampCodec{ScanLocation: loc},
		})
	}
	m.RegisterType(&pgtype.Type{
		Name:  "timestamptz",
		OID:   pgtype.TimestamptzOID,
		Codec: &pgtype.TimestamptzCodec{ScanLocation: time.UTC},
	})
	return nil
}

const (
	// PgUniqueViolationCode is the PostgreSQL error code for unique constraint violation.
	PgUniqueViolationCode = "23505"
	// PgForeignKeyViolationCode is the PostgreSQL error code for foreign key violation.
	PgForeignKeyViolationCode = "23503"
	// PgNotNullViolationCode is the PostgreSQL error code for not-null violation.
	PgNotNullViolationCode = "23502"
	// PgCheckViolationCode is the PostgreSQL error code for check constraint violation.
	PgCheckViolationCode = "23514"
	// PgExclusionViolationCode is the PostgreSQL error code for exclusion constraint violation.
	PgExclusionViolationCode = "23P01"
	// PgStringDataRightTruncationCode is the PostgreSQL error code for value too long for column type (DEV-6372).
	PgStringDataRightTruncationCode = "22001"
	// PgNumericValueOutOfRangeCode is the PostgreSQL error code for numeric value out of range (DEV-6372).
	PgNumericValueOutOfRangeCode = "22003"
	// PgInvalidDatetimeFormatCode is the PostgreSQL error code for invalid date or time format (DEV-6372).
	PgInvalidDatetimeFormatCode = "22007"
	// PgInvalidTextRepresentationCode is the PostgreSQL error code for invalid text representation (DEV-6372).
	PgInvalidTextRepresentationCode = "22P02"
	// PgQueryCanceledCode is the PostgreSQL error code for query_canceled,
	// including statement_timeout cancellations (DEV-6897).
	PgQueryCanceledCode = "57014"
)

// IsStatementTimeoutError reports whether err (anywhere in its wrap chain) is
// a PostgreSQL statement_timeout cancellation (SQLSTATE 57014, DEV-6897).
func IsStatementTimeoutError(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return pgErr.Code == PgQueryCanceledCode &&
		strings.Contains(strings.ToLower(pgErr.Message), "statement timeout")
}

// IsUniqueConstraintError checks if the error is a PostgreSQL unique constraint violation.
func IsUniqueConstraintError(err error) bool {
	// 1. Unwrap the error to see if it's a *pgconn.PgError
	var pgErr *pgconn.PgError

	// errors.As finds the first error in the chain that matches the target type
	if errors.As(err, &pgErr) {
		return pgErr.Code == PgUniqueViolationCode
	}

	return false
}

// AsPublicError translates a raw *pgconn.PgError for a client-facing constraint
// violation into a response.PublicError with a clean 4xx user message. It lets
// the GraphQL/REST layer degrade a routine user-input error (FK/unique/check/
// not-null/exclusion) into a proper 400/409 even when a service forgets to
// translate it, instead of leaking a generic 500.
//
// The constraint name is placed ONLY in the technical (first) argument and must
// never reach the user. Returns (nil, false) for anything that is not a
// recognized *pgconn.PgError so callers can fall back to their default handling.
func AsPublicError(err error) (response.PublicError, bool) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return nil, false
	}

	switch pgErr.Code {
	case PgForeignKeyViolationCode:
		// PostgreSQL populates Detail with "... is still referenced from table X"
		// for delete-side violations and "... is not present in table X" for
		// insert-side violations. Return a semantically correct message for each.
		if strings.Contains(pgErr.Detail, "still referenced from") {
			return response.NewBadRequest(
				"foreign key violation: "+pgErr.ConstraintName,
				"This record cannot be deleted because it is still in use.",
			), true
		}
		return response.NewBadRequest(
			"foreign key violation: "+pgErr.ConstraintName,
			"A referenced record was not found.",
		), true
	case PgUniqueViolationCode:
		return response.NewConflict(
			"unique violation: "+pgErr.ConstraintName,
			"This record already exists.",
		), true
	case PgExclusionViolationCode:
		return response.NewConflict(
			"exclusion violation: "+pgErr.ConstraintName,
			"This conflicts with an existing record.",
		), true
	case PgCheckViolationCode, PgNotNullViolationCode:
		return response.NewBadRequest(
			"constraint violation: "+pgErr.ConstraintName,
			"Some required information is missing or invalid.",
		), true
	case PgStringDataRightTruncationCode:
		return response.NewBadRequest(
			"string data right truncation: "+pgErr.Message,
			"One of the fields is too long. Shorten your input and try again.",
		), true
	case PgNumericValueOutOfRangeCode:
		return response.NewBadRequest(
			"numeric value out of range: "+pgErr.Message,
			"A number you entered is out of range.",
		), true
	case PgInvalidTextRepresentationCode:
		return response.NewBadRequest(
			"invalid text representation: "+pgErr.Message,
			"One of the fields has an invalid format.",
		), true
	case PgInvalidDatetimeFormatCode:
		return response.NewBadRequest(
			"invalid datetime format: "+pgErr.Message,
			"Invalid date or time format.",
		), true
	default:
		return nil, false
	}
}
