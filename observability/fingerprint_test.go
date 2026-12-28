package observability

import (
	"reflect"
	"testing"

	"github.com/TMS360/backend-pkg/middleware"
	"github.com/getsentry/sentry-go"
)

func makeExceptionEvent(exType, value string, fp []string) *sentry.Event {
	return &sentry.Event{
		Fingerprint: fp,
		Exception: []sentry.Exception{
			{Type: exType, Value: value},
		},
	}
}

// AC1: real dynamic error pairs from dev/staging/prod must collapse to the
// exact same Fingerprint while preserving the raw exception.value for humans.
func TestBeforeSend_CollapsesDynamicTokens(t *testing.T) {
	pairs := []struct {
		name   string
		exType string
		a      string
		b      string
	}{
		{
			name:   "getCompanyByDOT JSON request_id",
			exType: "*gqlerror.Error",
			a:      `input: getCompanyByDOT failed to verify DOT number: api returned unexpected status 404 (Body: {"status":"error","code":404,"message":"Application not found","request_id":"PGKI4hXWSMiZPBlVU79b0g"})`,
			b:      `input: getCompanyByDOT failed to verify DOT number: api returned unexpected status 404 (Body: {"status":"error","code":404,"message":"Application not found","request_id":"1_3a2BncROeIUVlYc9o55Q"})`,
		},
		{
			name:   "samsara JSON requestId",
			exType: "*errors.errorString",
			a:      `samsara list check failed for company 825dc625-f9b9-41c7-b5e8-c4e4d46b1694: primary vehicles: {"message":"invalid token","requestId":"jzpecplo-ppxsqlrz"}`,
			b:      `samsara list check failed for company bf9b2435-4575-4c3b-ba59-a2b035123ab7: primary vehicles: {"message":"invalid token","requestId":"njpinjgx-xzctuacn"}`,
		},
		{
			name:   "Go compound duration",
			exType: "*errors.errorString",
			a:      `accounting outbox lag 11h43m42s exceeds 5m0s threshold (pending_events=14)`,
			b:      `accounting outbox lag 5m23s exceeds 5m0s threshold (pending_events=99)`,
		},
		{
			name:   "Go decimal duration",
			exType: "*errors.errorString",
			a:      `slow inbox search: 1.234567s for 5 chars`,
			b:      `slow inbox search: 2.891012s for 12 chars`,
		},
		{
			name:   "hyphenated Load ID",
			exType: "*gqlerror.Error",
			a:      `input: createShipment Load ID DEV6285-DUP-my4f4gmi belongs to cancelled load #8722, which can still be brought back.`,
			b:      `input: createShipment Load ID DEV6285-DUP-my4f32xj belongs to cancelled load #8719, which can still be brought back.`,
		},
		{
			name:   "mixed alphanumeric truck and owner codes",
			exType: "*gqlerror.Error",
			a:      `input: deleteTruckOwner DEV5909-A TeamOwner MY0DUVNW46 still owns truck(s) Q59764465778. Reassign them first.`,
			b:      `input: deleteTruckOwner DEV5910-B TeamOwner AB9XYZ1234 still owns truck(s) Q59053086274. Reassign them first.`,
		},
		{
			name:   "prefixed vendor txn id",
			exType: "*errors.errorString",
			a:      `relay fuel txn_CcKgrbqe8RYoJd not charged: driver not synced (DRIVER_NOT_SYNCED)`,
			b:      `relay fuel txn_ZzAb1234567890 not charged: driver not synced (DRIVER_NOT_SYNCED)`,
		},
		{
			name:   "OpenShip shared-svc container host",
			exType: "*pgconn.ConnectError",
			a:      "failed to connect to `user=postgres database=telegram`: 10.147.51.3:5432 (shared-svc-9wfxu-f4c9sldxjt): dial error: timeout: context deadline exceeded",
			b:      "failed to connect to `user=postgres database=telegram`: 10.147.52.9:5432 (shared-svc-abc12-xyz9876543): dial error: timeout: context deadline exceeded",
		},
	}

	for _, tc := range pairs {
		t.Run(tc.name, func(t *testing.T) {
			evA := beforeSend(makeExceptionEvent(tc.exType, tc.a, nil), nil)
			evB := beforeSend(makeExceptionEvent(tc.exType, tc.b, nil), nil)

			if len(evA.Fingerprint) == 0 || len(evB.Fingerprint) == 0 {
				t.Fatalf("expected non-empty fingerprints, got A=%v B=%v", evA.Fingerprint, evB.Fingerprint)
			}
			if !reflect.DeepEqual(evA.Fingerprint, evB.Fingerprint) {
				t.Errorf("fingerprints differ:\n  A: %v\n  B: %v", evA.Fingerprint, evB.Fingerprint)
			}
			if evA.Exception[0].Value != tc.a || evB.Exception[0].Value != tc.b {
				t.Errorf("raw exception value was mutated")
			}
		})
	}
}

// AC2: explicit fingerprints (unauthorized, CaptureWithFingerprint, etc.) must
// never be overwritten.
func TestBeforeSend_PreservesExplicitFingerprint(t *testing.T) {
	want := []string{"ingest-failure", "relay_fuel", "no_driver"}
	ev := makeExceptionEvent(
		"*errors.errorString",
		`relay fuel txn_CcKgrbqe8RYoJd not charged: driver not synced`,
		append([]string(nil), want...),
	)
	got := beforeSend(ev, nil)
	if !reflect.DeepEqual(got.Fingerprint, want) {
		t.Errorf("Fingerprint = %v, want %v", got.Fingerprint, want)
	}
}

// AC3 + Edge: clean messages and normal UUID-only messages must keep an empty
// fingerprint so Bugsink v2 continues matching existing ERR-N issues.
func TestBeforeSend_LeavesCleanAndUUIDOnlyMessagesUntouched(t *testing.T) {
	clean := []struct {
		exType string
		val    string
	}{
		{"*gqlerror.Error", "input: getShipment shipment not found"},
		{"*gqlerror.Error", "input: generateInvoicePDF file not found: ebc6d8d0-d54a-4010-8ba6-3c82db948aba"},
		{"*errors.errorString", "rc import: cleared impossible dates on stop 1 (from 2027-12-27T09:30:00Z, to 2027-12-27T09:30:00Z) of rate con file 73e5a1b2-4444-404b-8399-b7e3f0d547f8"},
		{"*fmt.wrapError", "refresh shipment route: get shipment refs for company 825dc625-f9b9-41c7-b5e8-c4e4d46b1694: context deadline exceeded"},
		{"*gqlerror.Error", `input:3:5: Cannot query field "demoCompanies" on type "Query".`},
		{"*errors.errorString", "ERROR: duplicate key value violates unique constraint (SQLSTATE 23505) on S3 v2 SHA256 DRIVER_NOT_SYNCED"},
	}

	for _, tc := range clean {
		ev := beforeSend(makeExceptionEvent(tc.exType, tc.val, nil), nil)
		if len(ev.Fingerprint) != 0 {
			t.Errorf("expected empty fingerprint for %q, got %v", tc.val, ev.Fingerprint)
		}
	}
}

// AC4: distinct root errors must not merge even when both carry dynamic IDs.
func TestBeforeSend_DoesNotOverMergeDistinctErrors(t *testing.T) {
	evA := beforeSend(makeExceptionEvent(
		"*gqlerror.Error",
		`input: getCompanyByDOT failed to verify DOT number: api returned unexpected status 404 (Body: {"status":"error","code":404,"message":"Application not found","request_id":"aaa"})`,
		nil,
	), nil)
	evB := beforeSend(makeExceptionEvent(
		"*gqlerror.Error",
		`input: getCompanyByDOT failed to verify DOT number: api returned unexpected status 500 (Body: {"status":"error","code":500,"message":"Upstream unavailable","request_id":"bbb"})`,
		nil,
	), nil)

	if reflect.DeepEqual(evA.Fingerprint, evB.Fingerprint) {
		t.Errorf("distinct errors merged into same fingerprint: %v", evA.Fingerprint)
	}
}

// AC5 + gateway header preservation: /go/pkg/mod/ frames become in_app=false,
// /app/ frames stay in_app=true, and the router secret header is still stripped.
func TestBeforeSend_MarksModuleFramesAndDropsGatewayHeader(t *testing.T) {
	ev := &sentry.Event{
		Request: &sentry.Request{
			Headers: map[string]string{
				middleware.HeaderRouterSecret: "top-secret",
				"X-Request-Id":                "req-1",
			},
		},
		Exception: []sentry.Exception{
			{
				Type:  "*errors.errorString",
				Value: "boom",
				Stacktrace: &sentry.Stacktrace{
					Frames: []sentry.Frame{
						{AbsPath: "/app/internal/service/foo.go", InApp: true},
						{AbsPath: "/go/pkg/mod/github.com/!t!m!s360/backend-pkg@v0.1.10/observability/sentry.go", InApp: true},
						{AbsPath: "/go/pkg/mod/github.com/99designs/gqlgen@v0.17.85/graphql/executor/extensions.go", InApp: true},
					},
				},
			},
		},
	}

	got := beforeSend(ev, nil)
	frames := got.Exception[0].Stacktrace.Frames
	if !frames[0].InApp {
		t.Errorf("service frame /app/... should stay InApp=true")
	}
	if frames[1].InApp || frames[2].InApp {
		t.Errorf("/go/pkg/mod/ frames should be InApp=false, got %+v", frames)
	}
	if _, exists := got.Request.Headers[middleware.HeaderRouterSecret]; exists {
		t.Errorf("gateway header should have been stripped")
	}
	if got.Request.Headers["X-Request-Id"] != "req-1" {
		t.Errorf("unrelated header should be preserved")
	}
}
