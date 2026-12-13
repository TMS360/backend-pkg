package observability

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// DEV-5501. A history (activity) row that cannot be written used to print one
// log line and disappear: no Sentry issue, no count. These pin the reporter the
// shared writer and every service wrapper now call instead.

// lostHistoryTest resets the per-process counters (they are package globals that
// would otherwise leak between tests), captures the log, and gives back a
// context on a MockTransport-backed Sentry hub.
func lostHistoryTest(t *testing.T) (context.Context, *sentry.MockTransport, *bytes.Buffer) {
	t.Helper()

	lostHistoryCounter.Lock()
	lostHistoryCounter.lostSinceAlert = map[string]int{}
	lostHistoryCounter.lastAlert = map[string]time.Time{}
	lostHistoryCounter.Unlock()

	prevWindow := lostHistoryAlertWindow
	t.Cleanup(func() { lostHistoryAlertWindow = prevWindow })

	logs := &bytes.Buffer{}
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	ctx, mt := mockHubCtx(t, context.Background())
	return ctx, mt, logs
}

// openAlertWindow makes the next loss for this pair alert again, the way a
// minute passing does, without the test sleeping.
func openAlertWindow(entityType, action string) {
	lostHistoryCounter.Lock()
	defer lostHistoryCounter.Unlock()
	lostHistoryCounter.lastAlert[entityType+"/"+action] = time.Now().Add(-2 * lostHistoryAlertWindow)
}

// AC1 — a lost row reaches Sentry as one issue naming the record kind, the
// action and the record id, and the service log carries the same line.
func TestReportLostHistory_AlertsAndLogsWithRecordKindActionAndID(t *testing.T) {
	ctx, mt, logs := lostHistoryTest(t)
	entityID := uuid.New()

	ReportLostHistory(ctx, "trips", "trip.updated", entityID, errors.New("insert failed"))

	events := mt.Events()
	require.Len(t, events, 1, "one Sentry issue for the lost row")
	ev := events[0]
	assert.Equal(t, sentry.LevelError, ev.Level)
	assert.Equal(t, []string{"history-event-lost", "trips", "trip.updated"}, ev.Fingerprint,
		"one issue per record kind + action, whatever service lost the row")
	assert.Equal(t, "trips", ev.Tags["entity_type"])
	assert.Equal(t, "trip.updated", ev.Tags["action"])
	assert.Equal(t, entityID.String(), ev.Tags["entity_id"])

	assert.Contains(t, logs.String(), LostHistoryMessage, "the service log has the same line")
	assert.Contains(t, logs.String(), entityID.String())
	assert.Contains(t, logs.String(), "trip.updated")
}

// AC2 — every lost row writes its own log line, Sentry gets at most one alert
// per record kind + action per window, and each alert says how many rows were
// lost since the previous alert for that pair. Those numbers are the count.
func TestReportLostHistory_OneAlertPerWindowCountsTheRowsLostMeanwhile(t *testing.T) {
	ctx, mt, logs := lostHistoryTest(t)
	boom := errors.New("insert failed")

	for i := 0; i < 5; i++ {
		ReportLostHistory(ctx, "trips", "trip.updated", uuid.New(), boom)
	}

	require.Len(t, mt.Events(), 1, "a database outage must not flood Sentry")
	assert.Equal(t, "1", mt.Events()[0].Tags["lost_since_last_alert"],
		"the first alert of the window carries the loss that opened it")
	assert.Equal(t, 5, strings.Count(logs.String(), LostHistoryMessage),
		"the log keeps one line per lost row")

	openAlertWindow("trips", "trip.updated")
	ReportLostHistory(ctx, "trips", "trip.updated", uuid.New(), boom)

	events := mt.Events()
	require.Len(t, events, 2)
	assert.Equal(t, "5", events[1].Tags["lost_since_last_alert"],
		"the next alert carries the 4 suppressed rows plus this one")
	assert.Equal(t, 6, strings.Count(logs.String(), LostHistoryMessage))
}

// The window is per record kind AND action: a quiet pair must not hide another
// pair's first loss.
func TestReportLostHistory_WindowIsPerRecordKindAndAction(t *testing.T) {
	ctx, mt, _ := lostHistoryTest(t)
	boom := errors.New("insert failed")

	ReportLostHistory(ctx, "trips", "trip.updated", uuid.New(), boom)
	ReportLostHistory(ctx, "trips", "trip.created", uuid.New(), boom)
	ReportLostHistory(ctx, "invoices", "invoice.updated", uuid.New(), boom)
	ReportLostHistory(ctx, "trips", "trip.updated", uuid.New(), boom) // suppressed

	events := mt.Events()
	require.Len(t, events, 3)
	assert.Equal(t, []string{"history-event-lost", "trips", "trip.updated"}, events[0].Fingerprint)
	assert.Equal(t, []string{"history-event-lost", "trips", "trip.created"}, events[1].Fingerprint)
	assert.Equal(t, []string{"history-event-lost", "invoices", "invoice.updated"}, events[2].Fingerprint)
}

// AC5 — a lost row is real even when the database recovers. CaptureWithCtx
// downgrades the self-healing connection SQLSTATEs to a warning and sends
// nothing (DEV-851); the history report must not take that path, or an outage —
// the very thing that loses rows — would report none of them.
func TestReportLostHistory_TransientPostgresErrorIsStillReported(t *testing.T) {
	ctx, mt, logs := lostHistoryTest(t)
	dropped := &pgconn.PgError{Code: "57P01", Message: "terminating connection due to administrator command"}

	CaptureWithCtx(ctx, dropped)
	require.Empty(t, mt.Events(), "the ordinary capture still treats it as self-healing")

	ReportLostHistory(ctx, "trips", "trip.updated", uuid.New(), dropped)

	require.Len(t, mt.Events(), 1, "the lost row is reported even so")
	assert.Equal(t, sentry.LevelError, mt.Events()[0].Level)
	assert.Contains(t, logs.String(), LostHistoryMessage)
}

// Edge — the alert carries no personal data and no secret: the record kind, the
// action, the record id and the error text only. Event data never goes in, so a
// value that was never passed cannot appear anywhere in the event.
func TestReportLostHistory_CarriesNoEventData(t *testing.T) {
	ctx, mt, logs := lostHistoryTest(t)
	const secret = "Driver Jane Roe, rate 2450.00"

	ReportLostHistory(ctx, "trips", "trip.updated", uuid.New(), errors.New("insert failed"))

	ev := mt.Events()[0]

	// The reported text is the record kind, the action and the error — the
	// caller's data is not part of it, so a value never passed cannot appear.
	require.NotEmpty(t, ev.Exception)
	outer := ev.Exception[len(ev.Exception)-1]
	assert.Equal(t, LostHistoryMessage+": trips/trip.updated: insert failed", outer.Value)
	for _, x := range ev.Exception {
		assert.NotContains(t, x.Value, secret)
	}
	assert.NotContains(t, ev.Message, secret)
	assert.NotContains(t, logs.String(), secret)

	// Only the four agreed tags are added on top of the shared enrichment
	// (request_id / actor_type / company_id), and none of them is event data.
	for _, tag := range []string{"entity_type", "action", "entity_id", "lost_since_last_alert"} {
		assert.NotEmpty(t, ev.Tags[tag], "tag %q", tag)
	}
	for k, v := range ev.Tags {
		assert.NotContains(t, v, secret, "tag %q", k)
	}
}

// A disabled Sentry (empty DSN) must not stop the log line: the log is the
// count of record.
func TestReportLostHistory_LogsEvenWhenSentryIsDisabled(t *testing.T) {
	_, _, logs := lostHistoryTest(t)
	prev := enabled
	enabled = false
	t.Cleanup(func() { enabled = prev })

	ReportLostHistory(context.Background(), "trips", "trip.updated", uuid.New(), errors.New("insert failed"))

	assert.Contains(t, logs.String(), LostHistoryMessage)
}
