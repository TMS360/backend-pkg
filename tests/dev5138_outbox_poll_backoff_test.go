package tests

import (
	"testing"
	"time"

	"github.com/TMS360/backend-pkg/eventlog/outbox"
	"github.com/stretchr/testify/assert"
)

// DEV-5138 (auth staging pin port). The relay polled outbox_events every 500ms
// in every service, idle or not. An empty poll now doubles the wait up to
// outbox.MaxPollInterval; a poll that finds rows drops it back. The relay-driven
// tests live on main; this pin has no NewRelayWithRepository seam.

// AC1: empty polls back off up to the 5s cap.
func TestDEV5138_AC1_EmptyPollsBackOffToCap(t *testing.T) {
	assert.Equal(t, 500*time.Millisecond, outbox.MinPollInterval)
	assert.Equal(t, 5*time.Second, outbox.MaxPollInterval)

	want := []time.Duration{1 * time.Second, 2 * time.Second, 4 * time.Second, 5 * time.Second, 5 * time.Second}
	wait := outbox.MinPollInterval
	for i, w := range want {
		wait = outbox.NextPollInterval(wait, outbox.MinPollInterval, outbox.MaxPollInterval, 0)
		assert.Equal(t, w, wait, "empty poll #%d", i+1)
	}
}

// AC2: a poll that finds rows resets to the fast interval.
func TestDEV5138_AC2_RowsFoundResetsToFastInterval(t *testing.T) {
	for _, cur := range []time.Duration{500 * time.Millisecond, 2 * time.Second, 5 * time.Second} {
		assert.Equal(t, outbox.MinPollInterval,
			outbox.NextPollInterval(cur, outbox.MinPollInterval, outbox.MaxPollInterval, 1), "from %s", cur)
	}
}

// AC3: idle polls per hour drop by >= 80%.
func TestDEV5138_AC3_IdlePollRateDropsAtLeast80Percent(t *testing.T) {
	oldPerHour := float64(time.Hour / (500 * time.Millisecond))
	newPerHour := float64(time.Hour / outbox.MaxPollInterval)
	assert.GreaterOrEqual(t, 1-newPerHour/oldPerHour, 0.80)
}
