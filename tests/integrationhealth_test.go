package tests

import (
	"context"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TMS360/backend-pkg/integrationhealth"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIntegrationHealth_AC1_SuccessSetsConnected(t *testing.T) {
	companyID := uuid.New()
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	var alerts atomic.Int32
	tracker := integrationhealth.NewTracker(nil, func(_ context.Context, _ integrationhealth.Health) {
		alerts.Add(1)
	})

	h := tracker.RecordSuccess(companyID, "samsara", now)
	assert.Equal(t, companyID, h.CompanyID)
	assert.Equal(t, "samsara", h.ProviderKey)
	assert.Equal(t, integrationhealth.StatusConnected, h.Status)
	assert.Equal(t, 0, h.ConsecutiveFailures)
	require.NotNil(t, h.LastSuccessAt)
	assert.True(t, now.Equal(*h.LastSuccessAt))
	assert.NotEmpty(t, h.FixSettingsPath)
	assert.Equal(t, int32(0), alerts.Load())
}

func TestIntegrationHealth_AC2_TwoConsecutiveFailuresAndBugsinkDedupe(t *testing.T) {
	ctx := context.Background()
	companyID := uuid.New()
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	tests := []struct {
		name           string
		httpCode       int
		expectedStatus integrationhealth.Status
	}{
		{
			name:           "500 flips to DEGRADED on 2nd failure",
			httpCode:       http.StatusInternalServerError,
			expectedStatus: integrationhealth.StatusDegraded,
		},
		{
			name:           "401 flips to AUTH_EXPIRED on 2nd failure",
			httpCode:       http.StatusUnauthorized,
			expectedStatus: integrationhealth.StatusAuthExpired,
		},
		{
			name:           "403 flips to AUTH_EXPIRED on 2nd failure",
			httpCode:       http.StatusForbidden,
			expectedStatus: integrationhealth.StatusAuthExpired,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var alerts atomic.Int32
			tracker := integrationhealth.NewTracker(nil, func(_ context.Context, _ integrationhealth.Health) {
				alerts.Add(1)
			})

			tracker.RecordSuccess(companyID, "samsara", t0)

			// 1st transient failure: stays CONNECTED, no Bugsink alert.
			h1, alerted1 := tracker.RecordFailure(
				ctx, companyID, "samsara", tc.httpCode, "transient glitch", "/settings/integrations/samsara", t0.Add(time.Minute),
			)
			assert.False(t, alerted1)
			assert.Equal(t, int32(0), alerts.Load(), "1 single failure must NOT page Bugsink")
			assert.Equal(t, integrationhealth.StatusConnected, h1.Status)
			assert.Equal(t, 1, h1.ConsecutiveFailures)

			// 2nd consecutive failure: flips status, populates error + fixSettingsPath, emits 1 deduped Bugsink alert.
			h2, alerted2 := tracker.RecordFailure(
				ctx, companyID, "samsara", tc.httpCode, "provider rejected request", "/settings/integrations/samsara", t0.Add(2*time.Minute),
			)
			assert.True(t, alerted2)
			assert.Equal(t, int32(1), alerts.Load())
			assert.Equal(t, tc.expectedStatus, h2.Status)
			assert.Equal(t, 2, h2.ConsecutiveFailures)
			require.NotNil(t, h2.LastErrorMessage)
			assert.Equal(t, "provider rejected request", *h2.LastErrorMessage)
			assert.Equal(t, "/settings/integrations/samsara", h2.FixSettingsPath)
			require.NotNil(t, h2.LastErrorAt)

			// 3rd consecutive failure in same streak: still degraded/auth_expired, NO duplicate Bugsink alert.
			h3, alerted3 := tracker.RecordFailure(
				ctx, companyID, "samsara", tc.httpCode, "still failing", "", t0.Add(3*time.Minute),
			)
			assert.False(t, alerted3)
			assert.Equal(t, int32(1), alerts.Load(), "Bugsink alert must be deduped per failure streak")
			assert.Equal(t, tc.expectedStatus, h3.Status)
			assert.Equal(t, 3, h3.ConsecutiveFailures)
			assert.Equal(t, "/settings/integrations/samsara", h3.FixSettingsPath)
		})
	}
}

func TestIntegrationHealth_AC3_RecoveryResetsCounterAndAllowsNewAlertStreak(t *testing.T) {
	ctx := context.Background()
	companyID := uuid.New()
	t0 := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)

	var alerts atomic.Int32
	tracker := integrationhealth.NewTracker(nil, func(_ context.Context, _ integrationhealth.Health) {
		alerts.Add(1)
	})

	tracker.RecordSuccess(companyID, "fiveeld", t0)
	tracker.RecordFailure(ctx, companyID, "fiveeld", 500, "err 1", "", t0.Add(time.Minute))
	hFail, alerted := tracker.RecordFailure(ctx, companyID, "fiveeld", 500, "err 2", "", t0.Add(2*time.Minute))
	assert.True(t, alerted)
	assert.Equal(t, integrationhealth.StatusDegraded, hFail.Status)
	assert.Equal(t, 2, hFail.ConsecutiveFailures)

	// Recovery resets consecutiveFailures to 0 and returns CONNECTED.
	hRecovered := tracker.RecordSuccess(companyID, "fiveeld", t0.Add(3*time.Minute))
	assert.Equal(t, integrationhealth.StatusConnected, hRecovered.Status)
	assert.Equal(t, 0, hRecovered.ConsecutiveFailures)
	require.NotNil(t, hRecovered.LastSuccessAt)
	assert.True(t, t0.Add(3*time.Minute).Equal(*hRecovered.LastSuccessAt))

	// A new failure streak after recovery follows the 2-failure rule cleanly.
	hNext1, alerted1 := tracker.RecordFailure(ctx, companyID, "fiveeld", 401, "expired", "", t0.Add(4*time.Minute))
	assert.False(t, alerted1)
	assert.Equal(t, integrationhealth.StatusConnected, hNext1.Status)
	assert.Equal(t, int32(1), alerts.Load())

	hNext2, alerted2 := tracker.RecordFailure(ctx, companyID, "fiveeld", 401, "expired again", "", t0.Add(5*time.Minute))
	assert.True(t, alerted2)
	assert.Equal(t, integrationhealth.StatusAuthExpired, hNext2.Status)
	assert.Equal(t, int32(2), alerts.Load())
}

func TestIntegrationHealth_NotConnectedAndTenantIsolation(t *testing.T) {
	companyA := uuid.New()
	companyB := uuid.New()

	tracker := integrationhealth.NewTracker(nil, func(_ context.Context, _ integrationhealth.Health) {})
	tracker.RecordSuccess(companyA, "relay", time.Now().UTC())

	// Unconfigured provider for Company A returns NOT_CONNECTED cleanly.
	unconfigured := tracker.Get(companyA, "quickbooks")
	assert.Equal(t, integrationhealth.StatusNotConnected, unconfigured.Status)
	assert.Equal(t, 0, unconfigured.ConsecutiveFailures)
	assert.NotEmpty(t, unconfigured.FixSettingsPath)

	// Company B does not see Company A's relay connection.
	companyBRelay := tracker.Get(companyB, "relay")
	assert.Equal(t, integrationhealth.StatusNotConnected, companyBRelay.Status)
}

func TestIntegrationHealth_ConcurrentWorkersDedupeAlert(t *testing.T) {
	ctx := context.Background()
	companyID := uuid.New()
	var alerts atomic.Int32
	tracker := integrationhealth.NewTracker(nil, func(_ context.Context, _ integrationhealth.Health) {
		alerts.Add(1)
	})
	tracker.RecordSuccess(companyID, "dat", time.Now().UTC())

	const workers = 10
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			tracker.RecordFailure(ctx, companyID, "dat", 500, "timeout", "", time.Now().UTC())
		}()
	}
	wg.Wait()

	final := tracker.Get(companyID, "dat")
	assert.Equal(t, integrationhealth.StatusDegraded, final.Status)
	assert.Equal(t, workers, final.ConsecutiveFailures)
	assert.Equal(t, int32(1), alerts.Load(), "concurrent failures must fire exactly one Bugsink alert")
}

func TestIntegrationHealth_StatusSQLAndGQL(t *testing.T) {
	for _, st := range integrationhealth.AllStatuses {
		assert.True(t, st.IsValid())
		val, err := st.Value()
		require.NoError(t, err)
		assert.Equal(t, string(st), val)

		var scanned integrationhealth.Status
		require.NoError(t, scanned.Scan(val))
		assert.Equal(t, st, scanned)

		var unmarshaled integrationhealth.Status
		require.NoError(t, unmarshaled.UnmarshalGQL(string(st)))
		assert.Equal(t, st, unmarshaled)
	}

	var bad integrationhealth.Status
	assert.Error(t, bad.Scan("BOGUS"))
	assert.Error(t, bad.UnmarshalGQL("BOGUS"))
	assert.False(t, integrationhealth.Status("BOGUS").IsValid())
}

func TestIntegrationHealth_FirstFailureOnNotConnectedDoesNotMarkConnected(t *testing.T) {
	ctx := context.Background()
	companyID := uuid.New()
	t0 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	var alerts atomic.Int32
	tracker := integrationhealth.NewTracker(nil, func(_ context.Context, _ integrationhealth.Health) {
		alerts.Add(1)
	})

	// Never-connected provider: 1st failure must stay NOT_CONNECTED, not CONNECTED.
	h1, alerted1 := tracker.RecordFailure(ctx, companyID, "samsara", http.StatusInternalServerError, "dns timeout", "", t0)
	assert.False(t, alerted1)
	assert.Equal(t, int32(0), alerts.Load())
	assert.Equal(t, integrationhealth.StatusNotConnected, h1.Status)
	assert.Equal(t, 1, h1.ConsecutiveFailures)

	// 2nd consecutive failure flips to DEGRADED and emits one alert.
	h2, alerted2 := tracker.RecordFailure(ctx, companyID, "samsara", http.StatusInternalServerError, "dns timeout", "", t0.Add(time.Minute))
	assert.True(t, alerted2)
	assert.Equal(t, int32(1), alerts.Load())
	assert.Equal(t, integrationhealth.StatusDegraded, h2.Status)
	assert.Equal(t, 2, h2.ConsecutiveFailures)

	// Explicit NOT_CONNECTED row (after disconnect): 1st failure also stays NOT_CONNECTED.
	disconnected := integrationhealth.NextOnDisconnect(&h2, companyID, "samsara", false, t0.Add(2*time.Minute))
	assert.Equal(t, integrationhealth.StatusNotConnected, disconnected.Status)
	assert.Equal(t, 0, disconnected.ConsecutiveFailures)

	h3, alerted3 := integrationhealth.NextOnFailure(&disconnected, companyID, "samsara", http.StatusUnauthorized, "missing key", "", t0.Add(3*time.Minute))
	assert.False(t, alerted3)
	assert.Equal(t, integrationhealth.StatusNotConnected, h3.Status)
	assert.Equal(t, 1, h3.ConsecutiveFailures)
}

func TestIntegrationHealth_DisabledStaysDisabledOnFailures(t *testing.T) {
	companyID := uuid.New()
	t0 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	connected := integrationhealth.NextOnSuccess(nil, companyID, "relay", t0)
	disabled := integrationhealth.NextOnDisconnect(&connected, companyID, "relay", true, t0.Add(time.Minute))
	assert.Equal(t, integrationhealth.StatusDisabled, disabled.Status)
	assert.Equal(t, 0, disabled.ConsecutiveFailures)

	cur := disabled
	for i, code := range []int{http.StatusInternalServerError, http.StatusUnauthorized, http.StatusForbidden} {
		next, shouldAlert := integrationhealth.NextOnFailure(&cur, companyID, "relay", code, "stale worker", "", t0.Add(time.Duration(i+2)*time.Minute))
		assert.Equal(t, integrationhealth.StatusDisabled, next.Status, "failure %d on DISABLED must stay DISABLED", i+1)
		assert.False(t, shouldAlert, "failure %d on DISABLED must not emit Bugsink alert", i+1)
		assert.Equal(t, i+1, next.ConsecutiveFailures)
		cur = next
	}
}

func TestIntegrationHealth_RecoveryClearsErrorAndPreservesCustomFixPath(t *testing.T) {
	companyID := uuid.New()
	t0 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	h0 := integrationhealth.NextOnSuccess(nil, companyID, "samsara", t0)
	h1, _ := integrationhealth.NextOnFailure(&h0, companyID, "samsara", http.StatusInternalServerError, "err 1", "/settings/integrations/samsara", t0.Add(time.Minute))
	h2, _ := integrationhealth.NextOnFailure(&h1, companyID, "samsara", http.StatusInternalServerError, "err 2", "", t0.Add(2*time.Minute))
	assert.Equal(t, "/settings/integrations/samsara", h2.FixSettingsPath)
	require.NotNil(t, h2.LastErrorMessage)

	recovered := integrationhealth.NextOnSuccess(&h2, companyID, "samsara", t0.Add(3*time.Minute))
	assert.Equal(t, integrationhealth.StatusConnected, recovered.Status)
	assert.Equal(t, 0, recovered.ConsecutiveFailures)
	assert.Nil(t, recovered.LastErrorMessage, "RecordSuccess must clear lastErrorMessage")
	assert.Equal(t, "/settings/integrations/samsara", recovered.FixSettingsPath, "RecordSuccess must preserve custom fixSettingsPath")
	require.NotNil(t, recovered.LastErrorAt)
	assert.True(t, t0.Add(2*time.Minute).Equal(*recovered.LastErrorAt))
}

type recordLevelHandler struct {
	mu     sync.Mutex
	levels []slog.Level
}

func (h *recordLevelHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h *recordLevelHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	h.levels = append(h.levels, r.Level)
	h.mu.Unlock()
	return nil
}
func (h *recordLevelHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *recordLevelHandler) WithGroup(string) slog.Handler      { return h }

func TestIntegrationHealth_WarnLogOnFirstFailureAndErrorLogOnSecond(t *testing.T) {
	ctx := context.Background()
	companyID := uuid.New()
	t0 := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	spy := &recordLevelHandler{}
	var alerts atomic.Int32
	tracker := integrationhealth.NewTracker(slog.New(spy), func(_ context.Context, _ integrationhealth.Health) {
		alerts.Add(1)
	})

	tracker.RecordSuccess(companyID, "here", t0)
	_, alerted1 := tracker.RecordFailure(ctx, companyID, "here", http.StatusBadGateway, "transient 502", "", t0.Add(time.Minute))
	assert.False(t, alerted1)
	assert.Equal(t, int32(0), alerts.Load())

	_, alerted2 := tracker.RecordFailure(ctx, companyID, "here", http.StatusBadGateway, "persistent 502", "", t0.Add(2*time.Minute))
	assert.True(t, alerted2)
	assert.Equal(t, int32(1), alerts.Load())

	require.Equal(t, []slog.Level{slog.LevelWarn, slog.LevelError}, spy.levels)
}
