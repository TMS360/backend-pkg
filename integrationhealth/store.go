package integrationhealth

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/TMS360/backend-pkg/tmsdb"
	"github.com/google/uuid"
)

// Store provides atomic Postgres persistence for company_integration_health
// scoped by (company_id, provider_key).
type Store struct {
	tm tmsdb.TransactionManager
}

// NewStore creates a Postgres-backed Store using tm.
func NewStore(tm tmsdb.TransactionManager) *Store {
	return &Store{tm: tm}
}

const upsertSuccessSQL = `
INSERT INTO company_integration_health (
    company_id, provider_key, status, last_success_at,
    last_error_message, consecutive_failures, fix_settings_path, updated_at
) VALUES (?, ?, ?, ?, NULL, 0, ?, ?)
ON CONFLICT (company_id, provider_key) DO UPDATE SET
    status = EXCLUDED.status,
    last_success_at = EXCLUDED.last_success_at,
    last_error_message = NULL,
    consecutive_failures = 0,
    fix_settings_path = CASE
        WHEN btrim(company_integration_health.fix_settings_path) <> ''
            THEN company_integration_health.fix_settings_path
        ELSE EXCLUDED.fix_settings_path
    END,
    updated_at = EXCLUDED.updated_at
RETURNING company_id, provider_key, status, last_success_at, last_error_at,
          last_error_message, consecutive_failures, fix_settings_path, updated_at
`

const upsertFailureSQL = `
INSERT INTO company_integration_health (
    company_id, provider_key, status, last_error_at, last_error_message,
    consecutive_failures, fix_settings_path, updated_at
) VALUES (?, ?, ?, ?, ?, 1, ?, ?)
ON CONFLICT (company_id, provider_key) DO UPDATE SET
    consecutive_failures = company_integration_health.consecutive_failures + 1,
    status = CASE
        WHEN company_integration_health.status = 'DISABLED'
            THEN 'DISABLED'
        WHEN company_integration_health.consecutive_failures + 1 >= ?
            THEN ?
        WHEN company_integration_health.status IN ('NOT_CONNECTED', 'DEGRADED', 'AUTH_EXPIRED')
            THEN company_integration_health.status
        ELSE 'CONNECTED'
    END,
    last_error_at = EXCLUDED.last_error_at,
    last_error_message = EXCLUDED.last_error_message,
    fix_settings_path = COALESCE(
        NULLIF(?, ''),
        NULLIF(btrim(company_integration_health.fix_settings_path), ''),
        EXCLUDED.fix_settings_path
    ),
    updated_at = EXCLUDED.updated_at
RETURNING company_id, provider_key, status, last_success_at, last_error_at,
          last_error_message, consecutive_failures, fix_settings_path, updated_at
`

// RecordSuccess atomically upserts a successful sync for (companyID, providerKey),
// setting status = CONNECTED and resetting consecutive_failures = 0.
func (s *Store) RecordSuccess(
	ctx context.Context,
	companyID uuid.UUID,
	providerKey string,
	at time.Time,
) (Health, error) {
	key := NormalizeProviderKey(providerKey)
	ts := normalizeTime(at)
	fixPath := DefaultFixSettingsPath(key)

	var out Health
	err := s.tm.GetDB(ctx).Raw(
		upsertSuccessSQL,
		companyID, key, string(StatusConnected), ts, fixPath, ts,
	).Scan(&out).Error
	if err != nil {
		return Health{}, fmt.Errorf("upsert integration health success: %w", err)
	}
	return out, nil
}

// RecordFailure atomically increments consecutive_failures for (companyID, providerKey).
// When the counter reaches ConsecutiveFailureThreshold, status flips to
// AUTH_EXPIRED (401/403) or DEGRADED and shouldAlertBugsink is true exactly
// once per failure streak (even under concurrent workers).
func (s *Store) RecordFailure(
	ctx context.Context,
	companyID uuid.UUID,
	providerKey string,
	httpCode int,
	errMsg string,
	fixPath string,
	at time.Time,
) (Health, bool, error) {
	key := NormalizeProviderKey(providerKey)
	ts := normalizeTime(at)
	explicitFix := strings.TrimSpace(fixPath)
	insertFix := explicitFix
	if insertFix == "" {
		insertFix = DefaultFixSettingsPath(key)
	}
	var errPtr *string
	if trimmed := strings.TrimSpace(errMsg); trimmed != "" {
		errPtr = &trimmed
	}
	targetStatus := FailureStatus(httpCode)

	var out Health
	err := s.tm.GetDB(ctx).Raw(
		upsertFailureSQL,
		companyID, key, string(StatusNotConnected), ts, errPtr, insertFix, ts,
		ConsecutiveFailureThreshold, string(targetStatus), explicitFix,
	).Scan(&out).Error
	if err != nil {
		return Health{}, false, fmt.Errorf("upsert integration health failure: %w", err)
	}
	shouldAlert := out.Status != StatusDisabled && out.ConsecutiveFailures == ConsecutiveFailureThreshold
	return out, shouldAlert, nil
}

// ListByCompany returns all persisted integration health rows for companyID,
// ordered by provider_key ascending.
func (s *Store) ListByCompany(ctx context.Context, companyID uuid.UUID) ([]Health, error) {
	var rows []Health
	err := s.tm.GetDB(ctx).
		Where("company_id = ?", companyID).
		Order("provider_key ASC").
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("list integration health: %w", err)
	}
	return rows, nil
}
