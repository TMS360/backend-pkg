package integrationhealth

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/TMS360/backend-pkg/observability"
	"github.com/google/uuid"
)

// AlertFunc delivers a deduped Bugsink/Sentry alert when an integration reaches
// the consecutive-failure threshold.
type AlertFunc func(ctx context.Context, h Health)

// DefaultAlert sends one Bugsink/Sentry error event via observability.CaptureWithCtx.
func DefaultAlert(ctx context.Context, h Health) {
	msg := ""
	if h.LastErrorMessage != nil {
		msg = *h.LastErrorMessage
	}
	err := fmt.Errorf(
		"integration %s %s for company %s after %d consecutive failures: %s (fix: %s)",
		h.ProviderKey, h.Status, h.CompanyID.String(), h.ConsecutiveFailures, msg, h.FixSettingsPath,
	)
	observability.CaptureWithCtx(ctx, err)
}

// Tracker maintains thread-safe in-process IntegrationHealth state keyed by
// (company_id, provider_key) and applies the 2-consecutive-failure rule with
// warn logging on transient glitches and a single deduped Bugsink alert per
// failure streak.
type Tracker struct {
	mu      sync.Mutex
	entries map[trackerKey]Health
	logger  *slog.Logger
	alertFn AlertFunc
}

type trackerKey struct {
	companyID   uuid.UUID
	providerKey string
}

// NewTracker creates a Tracker. Passing nil logger uses slog.Default(); passing
// nil alertFn uses DefaultAlert.
func NewTracker(logger *slog.Logger, alertFn AlertFunc) *Tracker {
	if logger == nil {
		logger = slog.Default()
	}
	if alertFn == nil {
		alertFn = DefaultAlert
	}
	return &Tracker{
		entries: make(map[trackerKey]Health),
		logger:  logger,
		alertFn: alertFn,
	}
}

// RecordSuccess marks a successful sync for (companyID, providerKey), resetting
// consecutiveFailures to 0 and status to CONNECTED.
func (t *Tracker) RecordSuccess(companyID uuid.UUID, providerKey string, at time.Time) Health {
	key := trackerKey{companyID: companyID, providerKey: NormalizeProviderKey(providerKey)}

	t.mu.Lock()
	var prev *Health
	if cur, ok := t.entries[key]; ok {
		prev = &cur
	}
	next := NextOnSuccess(prev, companyID, key.providerKey, at)
	t.entries[key] = next
	t.mu.Unlock()

	return next
}

// RecordFailure records a sync failure for (companyID, providerKey).
// One transient failure logs a warning and keeps CONNECTED. The 2nd consecutive
// failure flips to DEGRADED (or AUTH_EXPIRED on 401/403) and emits one deduped
// Bugsink alert. Returns the updated Health and whether a Bugsink alert fired.
func (t *Tracker) RecordFailure(
	ctx context.Context,
	companyID uuid.UUID,
	providerKey string,
	httpCode int,
	errMsg string,
	fixPath string,
	at time.Time,
) (Health, bool) {
	key := trackerKey{companyID: companyID, providerKey: NormalizeProviderKey(providerKey)}

	t.mu.Lock()
	var prev *Health
	if cur, ok := t.entries[key]; ok {
		prev = &cur
	}
	next, shouldAlert := NextOnFailure(prev, companyID, key.providerKey, httpCode, errMsg, fixPath, at)
	t.entries[key] = next
	t.mu.Unlock()

	LogAndAlertFailure(ctx, t.logger, t.alertFn, next, httpCode, shouldAlert)
	return next, shouldAlert
}

// Get returns the current health for (companyID, providerKey), or a clean
// NOT_CONNECTED entry if none has been recorded.
func (t *Tracker) Get(companyID uuid.UUID, providerKey string) Health {
	key := trackerKey{companyID: companyID, providerKey: NormalizeProviderKey(providerKey)}

	t.mu.Lock()
	cur, ok := t.entries[key]
	t.mu.Unlock()

	if !ok {
		return NotConnected(companyID, key.providerKey)
	}
	return cur
}

// LogAndAlertFailure emits a WARN log for a single transient failure, or an
// ERROR log plus one deduped Bugsink alert when shouldAlert is true.
func LogAndAlertFailure(
	ctx context.Context,
	logger *slog.Logger,
	alertFn AlertFunc,
	h Health,
	httpCode int,
	shouldAlert bool,
) {
	if logger == nil {
		logger = slog.Default()
	}
	msg := ""
	if h.LastErrorMessage != nil {
		msg = *h.LastErrorMessage
	}
	if !shouldAlert {
		logger.WarnContext(ctx, "integration transient failure",
			"company_id", h.CompanyID.String(),
			"provider_key", h.ProviderKey,
			"http_code", httpCode,
			"status", h.Status,
			"consecutive_failures", h.ConsecutiveFailures,
			"err", msg,
		)
		return
	}
	logger.ErrorContext(ctx, "integration health degraded",
		"company_id", h.CompanyID.String(),
		"provider_key", h.ProviderKey,
		"http_code", httpCode,
		"status", h.Status,
		"consecutive_failures", h.ConsecutiveFailures,
		"fix_settings_path", h.FixSettingsPath,
		"err", msg,
	)
	if alertFn == nil {
		alertFn = DefaultAlert
	}
	alertFn(ctx, h)
}
