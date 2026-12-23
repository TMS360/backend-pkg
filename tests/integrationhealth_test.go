package tests

import (
	"context"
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
