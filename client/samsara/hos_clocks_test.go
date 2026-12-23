package samsara

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/TMS360/backend-pkg/config"
)

func TestGetHOSClocks_PaginationAndNegativeValues(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/fleet/hos/clocks" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer test-token" {
			t.Fatalf("unexpected auth header: %s", r.Header.Get("Authorization"))
		}
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("after") == "" {
			_, _ = w.Write([]byte(`{
				"data": [{
					"driver": {"id": "sam-1", "name": "Alice", "externalIds": {"tms_driver_id": "11111111-1111-1111-1111-111111111111"}},
					"currentDutyStatus": {"hosStatusType": "driving"},
					"clocks": {
						"break": {"timeUntilBreakDurationMs": 14400000},
						"drive": {"driveRemainingDurationMs": 36000000},
						"shift": {"shiftRemainingDurationMs": 43200000},
						"cycle": {"cycleRemainingDurationMs": 180000000}
					},
					"violations": {"cycleViolationDurationMs": 0, "shiftDrivingViolationDurationMs": 0}
				}],
				"pagination": {"endCursor": "cur-2", "hasNextPage": true}
			}`))
			return
		}
		if r.URL.Query().Get("after") != "cur-2" {
			t.Fatalf("expected cursor cur-2, got %q", r.URL.Query().Get("after"))
		}
		_, _ = w.Write([]byte(`{
			"data": [{
				"driver": {"id": "sam-2", "name": "Bob"},
				"currentDutyStatus": {"hosStatusType": "driving"},
				"clocks": {
					"break": {"timeUntilBreakDurationMs": -600000},
					"drive": {"driveRemainingDurationMs": -1800000},
					"shift": {"shiftRemainingDurationMs": 1200000},
					"cycle": {"cycleRemainingDurationMs": 90000000}
				},
				"violations": {"cycleViolationDurationMs": 0, "shiftDrivingViolationDurationMs": 1800000}
			}],
			"pagination": {"endCursor": "", "hasNextPage": false}
		}`))
	}))
	defer srv.Close()

	client, err := NewClient(config.SamsaraConfig{Host: srv.URL}, "test-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	entries, err := client.GetHOSClocks(context.Background())
	if err != nil {
		t.Fatalf("GetHOSClocks: %v", err)
	}
	if calls != 2 {
		t.Fatalf("expected 2 paginated calls, got %d", calls)
	}
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(entries))
	}
	if entries[0].Driver.ID != "sam-1" || entries[0].Clocks.Drive.DriveRemainingDurationMs != 36000000 {
		t.Fatalf("unexpected first entry: %+v", entries[0])
	}
	if entries[1].Driver.ID != "sam-2" || entries[1].Clocks.Drive.DriveRemainingDurationMs != -1800000 {
		t.Fatalf("expected negative drive overrun preserved, got %+v", entries[1].Clocks.Drive)
	}
	if entries[1].Violations.ShiftDrivingViolationDurationMs != 1800000 {
		t.Fatalf("expected violation duration 1800000, got %+v", entries[1].Violations)
	}
}

func TestGetHOSClocks_AuthError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"message":"Invalid token"}`))
	}))
	defer srv.Close()

	client, err := NewClient(config.SamsaraConfig{Host: srv.URL}, "bad-token")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	_, err = client.GetHOSClocks(context.Background())
	var ae *AuthError
	if !errors.As(err, &ae) || ae.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 AuthError, got %v", err)
	}
}
