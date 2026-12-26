package integrationhealth

import (
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ConsecutiveFailureThreshold is the number of back-to-back failures required
// before an integration flips from CONNECTED to DEGRADED or AUTH_EXPIRED and
// emits a Bugsink alert. A single transient glitch stays CONNECTED.
const ConsecutiveFailureThreshold = 2

// DefaultSettingsPath is the fallback Settings › Integrations route used when a
// provider does not supply a more specific fixSettingsPath (BL §18.1b).
const DefaultSettingsPath = "/settings/integrations"

// ProviderDef describes a registered external integration provider and its
// default Settings › Integrations path.
type ProviderDef struct {
	Key             string
	FixSettingsPath string
}

// DefaultProviders lists the standard external integrations tracked by Setup
// Readiness and Settings › Integrations.
var DefaultProviders = []ProviderDef{
	{Key: "samsara", FixSettingsPath: "/settings/integrations?provider=samsara"},
	{Key: "fiveeld", FixSettingsPath: "/settings/integrations?provider=fiveeld"},
	{Key: "here", FixSettingsPath: "/settings/integrations?provider=here"},
	{Key: "resend", FixSettingsPath: "/settings/integrations?provider=resend"},
	{Key: "relay", FixSettingsPath: "/settings/integrations?provider=relay"},
	{Key: "wex_efs", FixSettingsPath: "/settings/integrations?provider=wex_efs"},
	{Key: "rts", FixSettingsPath: "/settings/integrations?provider=rts"},
	{Key: "prepass", FixSettingsPath: "/settings/integrations?provider=prepass"},
	{Key: "dat", FixSettingsPath: "/settings/integrations?provider=dat"},
	{Key: "quickbooks", FixSettingsPath: "/settings/integrations?provider=quickbooks"},
	{Key: "macropoint", FixSettingsPath: "/settings/integrations?provider=macropoint"},
}

var defaultFixPathByKey = func() map[string]string {
	m := make(map[string]string, len(DefaultProviders))
	for _, p := range DefaultProviders {
		m[p.Key] = p.FixSettingsPath
	}
	return m
}()

// DefaultFixSettingsPath returns the Settings › Integrations fix path for a
// provider key, falling back to DefaultSettingsPath for unknown keys.
func DefaultFixSettingsPath(providerKey string) string {
	key := NormalizeProviderKey(providerKey)
	if p, ok := defaultFixPathByKey[key]; ok {
		return p
	}
	if key == "" {
		return DefaultSettingsPath
	}
	return DefaultSettingsPath + "?provider=" + key
}

// NormalizeProviderKey canonicalizes a provider key (trimmed lowercase).
func NormalizeProviderKey(providerKey string) string {
	return strings.ToLower(strings.TrimSpace(providerKey))
}

// IsAuthHTTPStatus reports whether an HTTP status code from a provider
// indicates expired or rejected credentials (401/403).
func IsAuthHTTPStatus(httpCode int) bool {
	return httpCode == http.StatusUnauthorized || httpCode == http.StatusForbidden
}

// Health is the shared per-company, per-provider connection-health record.
type Health struct {
	CompanyID           uuid.UUID  `json:"company_id" gorm:"type:uuid;primaryKey"`
	ProviderKey         string     `json:"provider_key" gorm:"type:varchar(64);primaryKey"`
	Status              Status     `json:"status" gorm:"type:varchar(32);not null;default:'NOT_CONNECTED'"`
	LastSuccessAt       *time.Time `json:"last_success_at,omitempty" gorm:"type:timestamptz"`
	LastErrorAt         *time.Time `json:"last_error_at,omitempty" gorm:"type:timestamptz"`
	LastErrorMessage    *string    `json:"last_error_message,omitempty" gorm:"type:text"`
	ConsecutiveFailures int        `json:"consecutive_failures" gorm:"not null;default:0"`
	FixSettingsPath     string     `json:"fix_settings_path" gorm:"type:varchar(255);not null;default:''"`
	UpdatedAt           time.Time  `json:"updated_at" gorm:"type:timestamptz;not null;default:now()"`
}

// TableName binds Health to company_integration_health.
func (Health) TableName() string { return "company_integration_health" }

// NotConnected returns a clean NOT_CONNECTED health entry for a provider that
// has never been configured for companyID.
func NotConnected(companyID uuid.UUID, providerKey string) Health {
	key := NormalizeProviderKey(providerKey)
	return Health{
		CompanyID:           companyID,
		ProviderKey:         key,
		Status:              StatusNotConnected,
		ConsecutiveFailures: 0,
		FixSettingsPath:     DefaultFixSettingsPath(key),
	}
}

// NextOnSuccess computes the next Health state after a successful sync.
// It resets consecutiveFailures to 0 and sets status to CONNECTED.
func NextOnSuccess(prev *Health, companyID uuid.UUID, providerKey string, at time.Time) Health {
	key := NormalizeProviderKey(providerKey)
	ts := normalizeTime(at)

	next := Health{
		CompanyID:           companyID,
		ProviderKey:         key,
		Status:              StatusConnected,
		LastSuccessAt:       &ts,
		ConsecutiveFailures: 0,
		FixSettingsPath:     resolveFixPath("", prev, key),
		UpdatedAt:           ts,
	}
	if prev != nil {
		next.LastErrorAt = prev.LastErrorAt
	}
	return next
}

// NextOnFailure computes the next Health state after a failed sync and reports
// whether this transition should emit a deduped Bugsink alert.
//
// 1st transient failure keeps status CONNECTED (consecutiveFailures = 1) and
// returns shouldAlertBugsink = false. The 2nd consecutive failure flips status
// to AUTH_EXPIRED (on 401/403) or DEGRADED, populates lastErrorMessage and
// fixSettingsPath, and returns shouldAlertBugsink = true. Subsequent failures
// in the same streak stay DEGRADED / AUTH_EXPIRED with shouldAlertBugsink = false.
func NextOnFailure(
	prev *Health,
	companyID uuid.UUID,
	providerKey string,
	httpCode int,
	errMsg string,
	fixPath string,
	at time.Time,
) (Health, bool) {
	key := NormalizeProviderKey(providerKey)
	ts := normalizeTime(at)

	prevFailures := 0
	if prev != nil {
		prevFailures = prev.ConsecutiveFailures
	}
	failures := prevFailures + 1

	next := Health{
		CompanyID:           companyID,
		ProviderKey:         key,
		LastErrorAt:         &ts,
		ConsecutiveFailures: failures,
		FixSettingsPath:     resolveFixPath(fixPath, prev, key),
		UpdatedAt:           ts,
	}
	if prev != nil {
		next.LastSuccessAt = prev.LastSuccessAt
	}
	if trimmed := strings.TrimSpace(errMsg); trimmed != "" {
		next.LastErrorMessage = &trimmed
	}

	if prev != nil && prev.Status == StatusDisabled {
		next.Status = StatusDisabled
		return next, false
	}

	if failures < ConsecutiveFailureThreshold {
		next.Status = statusBeforeThreshold(prev)
		return next, false
	}

	next.Status = FailureStatus(httpCode)
	shouldAlert := prevFailures < ConsecutiveFailureThreshold
	return next, shouldAlert
}

// NextOnDisconnect computes the next Health state when an admin disables or
// disconnects an integration.
func NextOnDisconnect(prev *Health, companyID uuid.UUID, providerKey string, disabled bool, at time.Time) Health {
	key := NormalizeProviderKey(providerKey)
	ts := normalizeTime(at)
	st := StatusNotConnected
	if disabled {
		st = StatusDisabled
	}
	next := Health{
		CompanyID:           companyID,
		ProviderKey:         key,
		Status:              st,
		ConsecutiveFailures: 0,
		FixSettingsPath:     resolveFixPath("", prev, key),
		UpdatedAt:           ts,
	}
	if prev != nil {
		next.LastSuccessAt = prev.LastSuccessAt
		next.LastErrorAt = prev.LastErrorAt
	}
	return next
}

// FailureStatus returns AUTH_EXPIRED for HTTP 401/403 and DEGRADED otherwise.
func FailureStatus(httpCode int) Status {
	if IsAuthHTTPStatus(httpCode) {
		return StatusAuthExpired
	}
	return StatusDegraded
}

func statusBeforeThreshold(prev *Health) Status {
	if prev == nil {
		return StatusNotConnected
	}
	switch prev.Status {
	case StatusConnected, StatusDegraded, StatusAuthExpired, StatusDisabled, StatusNotConnected:
		return prev.Status
	default:
		return StatusNotConnected
	}
}

func resolveFixPath(explicit string, prev *Health, key string) string {
	if trimmed := strings.TrimSpace(explicit); trimmed != "" {
		return trimmed
	}
	if prev != nil && strings.TrimSpace(prev.FixSettingsPath) != "" {
		return strings.TrimSpace(prev.FixSettingsPath)
	}
	return DefaultFixSettingsPath(key)
}

func normalizeTime(at time.Time) time.Time {
	if at.IsZero() {
		return time.Now().UTC()
	}
	return at.UTC()
}
