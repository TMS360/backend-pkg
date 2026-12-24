package observability

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/TMS360/backend-pkg/consts"
	"github.com/TMS360/backend-pkg/middleware"
	"github.com/getsentry/sentry-go"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
)

// mockHubCtx wires a MockTransport-backed hub onto a context and flips the
// package `enabled` flag on for the duration of the test.
func mockHubCtx(t *testing.T, ctx context.Context) (context.Context, *sentry.MockTransport) {
	t.Helper()
	mt := &sentry.MockTransport{}
	client, err := sentry.NewClient(sentry.ClientOptions{
		Transport:  mt,
		SampleRate: 1.0, // never sample out
	})
	if err != nil {
		t.Fatalf("sentry.NewClient: %v", err)
	}
	hub := sentry.NewHub(client, sentry.NewScope())

	prev := enabled
	enabled = true
	t.Cleanup(func() { enabled = prev })

	return sentry.SetHubOnContext(ctx, hub), mt
}

// CaptureWarningWithCtx must send at Warning level and enrich the event with the
// request_id and actor identity so user friction is filterable in Sentry.
func TestCaptureWarningWithCtx_LevelAndActorTags(t *testing.T) {
	companyID := uuid.New()
	actor := &consts.Actor{
		ID:     uuid.New(),
		Claims: &consts.UserClaims{CompanyID: &companyID},
	}
	ctx, mt := mockHubCtx(t, context.Background())
	ctx = middleware.WithRequestID(ctx, "req-42")
	ctx = middleware.WithActor(ctx, actor)

	CaptureWarningWithCtx(ctx, errors.New("paydown too large"))

	events := mt.Events()
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	ev := events[0]
	if ev.Level != sentry.LevelWarning {
		t.Errorf("Level = %q, want %q", ev.Level, sentry.LevelWarning)
	}
	if ev.Tags["actor_type"] != "user" {
		t.Errorf("actor_type = %q, want %q", ev.Tags["actor_type"], "user")
	}
	if ev.Tags["company_id"] != companyID.String() {
		t.Errorf("company_id = %q, want %q", ev.Tags["company_id"], companyID.String())
	}
	if ev.Tags["request_id"] != "req-42" {
		t.Errorf("request_id = %q, want %q", ev.Tags["request_id"], "req-42")
	}
	if ev.User.ID != actor.ID.String() {
		t.Errorf("User.ID = %q, want %q", ev.User.ID, actor.ID.String())
	}
}

// CaptureWithCtx must keep sending at Error level.
func TestCaptureWithCtx_LevelError(t *testing.T) {
	ctx, mt := mockHubCtx(t, context.Background())

	CaptureWithCtx(ctx, errors.New("boom"))

	events := mt.Events()
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	if events[0].Level != sentry.LevelError {
		t.Errorf("Level = %q, want %q", events[0].Level, sentry.LevelError)
	}
}

// A system actor must be tagged as such and carry no user id.
func TestEnrichWithActor_SystemActor(t *testing.T) {
	ctx, mt := mockHubCtx(t, context.Background())
	ctx = middleware.WithSystemActor(ctx)

	CaptureWarningWithCtx(ctx, errors.New("x"))

	events := mt.Events()
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	if events[0].Tags["actor_type"] != "system" {
		t.Errorf("actor_type = %q, want %q", events[0].Tags["actor_type"], "system")
	}
}

// When Sentry is disabled both helpers must be safe no-ops.
func TestCapture_DisabledIsNoop(t *testing.T) {
	prev := enabled
	enabled = false
	t.Cleanup(func() { enabled = prev })

	// Must not panic despite a nil-actor, no-hub context.
	CaptureWarningWithCtx(context.Background(), errors.New("x"))
	CaptureWithCtx(context.Background(), errors.New("y"))
	CaptureWithFingerprint(context.Background(), errors.New("z"), []string{"accounting-outbox-lag"}, map[string]string{"lag": "6m0s"})
}

// CaptureWithFingerprint must collapse dynamic error messages under one fixed
// fingerprint while preserving each event's tags and message (DEV-6191).
func TestCaptureWithFingerprint_GroupsDifferentMessagesAndSetsTags(t *testing.T) {
	ctx, mt := mockHubCtx(t, context.Background())
	fp := []string{"accounting-outbox-lag"}

	CaptureWithFingerprint(ctx,
		errors.New("accounting outbox lag 6m0s exceeds 5m0s threshold (pending_events=3)"),
		fp,
		map[string]string{"lag": "6m0s", "threshold": "5m0s", "pending_events": "3"},
	)
	CaptureWithFingerprint(ctx,
		errors.New("accounting outbox lag 11h8m19s exceeds 5m0s threshold (pending_events=52)"),
		fp,
		map[string]string{"lag": "11h8m19s", "threshold": "5m0s", "pending_events": "52"},
	)

	events := mt.Events()
	if len(events) != 2 {
		t.Fatalf("got %d events, want 2", len(events))
	}
	for i, ev := range events {
		if ev.Level != sentry.LevelError {
			t.Errorf("event %d Level = %q, want %q", i, ev.Level, sentry.LevelError)
		}
		if !reflect.DeepEqual(ev.Fingerprint, fp) {
			t.Errorf("event %d Fingerprint = %v, want %v", i, ev.Fingerprint, fp)
		}
	}
	if events[0].Tags["lag"] != "6m0s" || events[0].Tags["threshold"] != "5m0s" || events[0].Tags["pending_events"] != "3" {
		t.Errorf("event 0 tags = %v", events[0].Tags)
	}
	if events[1].Tags["lag"] != "11h8m19s" || events[1].Tags["threshold"] != "5m0s" || events[1].Tags["pending_events"] != "52" {
		t.Errorf("event 1 tags = %v", events[1].Tags)
	}
	if len(events[0].Exception) == 0 || events[0].Exception[0].Value != "accounting outbox lag 6m0s exceeds 5m0s threshold (pending_events=3)" {
		t.Errorf("event 0 exception = %+v", events[0].Exception)
	}
	if len(events[1].Exception) == 0 || events[1].Exception[0].Value != "accounting outbox lag 11h8m19s exceeds 5m0s threshold (pending_events=52)" {
		t.Errorf("event 1 exception = %+v", events[1].Exception)
	}
}

// Empty fingerprint keeps default grouping; nil error is a no-op; transient PG
// errors are suppressed like CaptureWithCtx.
func TestCaptureWithFingerprint_EdgeCases(t *testing.T) {
	ctx, mt := mockHubCtx(t, context.Background())

	CaptureWithFingerprint(ctx, nil, []string{"k"}, nil)
	CaptureWithFingerprint(ctx, &pgconn.PgError{Code: "57P01"}, []string{"k"}, nil)
	CaptureWithFingerprint(ctx, errors.New("default group"), nil, nil)

	events := mt.Events()
	if len(events) != 1 {
		t.Fatalf("got %d events, want 1", len(events))
	}
	if len(events[0].Fingerprint) != 0 {
		t.Errorf("Fingerprint = %v, want empty", events[0].Fingerprint)
	}
}
