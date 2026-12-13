package observability

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/google/uuid"
)

// LostHistoryMessage is the fixed log line a lost history (activity) event
// writes. It is fixed on purpose: the number of lines with this message is the
// count of lost rows, and there is no metrics system to count them in (DEV-5501).
const LostHistoryMessage = "history event lost"

// lostHistoryAlertWindow is how long one record kind + action stays quiet in
// Sentry after an alert. A database outage loses a row per write, so without it
// one outage opens thousands of events; the log still keeps every line and the
// next alert says how many were lost meanwhile.
var lostHistoryAlertWindow = time.Minute

// lostHistoryCounter is the in-process count of losses per fingerprint since
// that fingerprint's last Sentry alert. Several services and several replicas
// each keep their own; the alert says what this process lost.
var lostHistoryCounter = struct {
	sync.Mutex
	lostSinceAlert map[string]int
	lastAlert      map[string]time.Time
}{
	lostSinceAlert: map[string]int{},
	lastAlert:      map[string]time.Time{},
}

// ReportLostHistory records that a history (activity) event could not be
// written, so the loss is visible instead of silent (DEV-5501).
//
// Every loss writes one slog line with the fixed message LostHistoryMessage.
// Sentry gets at most one event per (entityType, action) per minute, carrying
// lost_since_last_alert — the number of rows this process lost for that pair
// since its previous alert — so the alert count times that number is the real
// count. The event is sent at error level and deliberately NOT through
// CaptureWithCtx: a connection drop that CaptureWithCtx treats as self-healing
// still costs a history row, so it must be reported.
//
// The caller never fails on a lost history row: this function only reports, it
// returns nothing and the business change is still saved.
//
// It carries the record kind, the action, the record id and the error text
// only. Never pass event data, names or amounts — the alert leaves the company.
func ReportLostHistory(ctx context.Context, entityType, action string, entityID uuid.UUID, err error) {
	slog.ErrorContext(ctx, LostHistoryMessage,
		"entity_type", entityType,
		"action", action,
		"entity_id", entityID.String(),
		"err", err)

	lost, alert := recordLostHistory(entityType, action)
	if !alert {
		return
	}

	captureWithLevel(ctx, fmt.Errorf("%s: %s/%s: %w", LostHistoryMessage, entityType, action, err),
		sentry.LevelError, func(scope *sentry.Scope) {
			// One Sentry issue per record kind + action, whatever service or call
			// site lost the row.
			scope.SetFingerprint([]string{"history-event-lost", entityType, action})
			scope.SetTag("entity_type", entityType)
			scope.SetTag("action", action)
			scope.SetTag("entity_id", entityID.String())
			scope.SetTag("lost_since_last_alert", fmt.Sprint(lost))
		})
}

// recordLostHistory counts the loss and reports whether this one opens the
// alert window for its fingerprint. When it does, it returns the number of rows
// lost since the previous alert (this one included) and resets the count.
func recordLostHistory(entityType, action string) (lostSinceLastAlert int, alert bool) {
	key := entityType + "/" + action

	lostHistoryCounter.Lock()
	defer lostHistoryCounter.Unlock()

	lostHistoryCounter.lostSinceAlert[key]++
	if last, ok := lostHistoryCounter.lastAlert[key]; ok && time.Since(last) < lostHistoryAlertWindow {
		return 0, false
	}

	lost := lostHistoryCounter.lostSinceAlert[key]
	lostHistoryCounter.lostSinceAlert[key] = 0
	lostHistoryCounter.lastAlert[key] = time.Now()
	return lost, true
}
