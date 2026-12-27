package samsara

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func safetyScoresV2PageResponse(call int) DriverSafetyScoresResponse {
	if call == 1 {
		return DriverSafetyScoresResponse{
			Data: []DriverSafetyScoreV2{
				{
					DriverID:              "d1",
					DriverScore:           92,
					DriveTimeMilliseconds: 36000000,
					DriveDistanceMeters:   1609344,
					Behaviors: []SafetyScoreBehavior{
						{BehaviorType: "braking", Count: 2, ScoreImpact: -2.0},
						{BehaviorType: "acceleration", Count: 1, ScoreImpact: -1.0},
					},
					Speeding: []SafetyScoreSpeeding{
						{SpeedingType: "light", DurationMilliseconds: 180000, ScoreImpact: -0.5},
						{SpeedingType: "severe", DurationMilliseconds: 60000, ScoreImpact: -3.0},
					},
				},
			},
			Pagination: Pagination{HasNextPage: true, EndCursor: "cursor-2"},
		}
	}
	return DriverSafetyScoresResponse{
		Data:       []DriverSafetyScoreV2{{DriverID: "d2", DriverScore: 84, DriveDistanceMeters: 804672}},
		Pagination: Pagination{HasNextPage: false},
	}
}

func TestGetDriverSafetyScoresV2_PaginationAndDecoding(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/safety-scores/drivers" || r.URL.Query().Get("driverIds") != "d1,d2" {
			t.Fatalf("unexpected request: %s?%s", r.URL.Path, r.URL.RawQuery)
		}
		if r.URL.Query().Get("startTime") != "2026-12-01T00:00:00Z" || r.URL.Query().Get("endTime") != "2026-12-27T00:00:00Z" {
			t.Fatalf("unexpected time bounds: %s", r.URL.RawQuery)
		}
		if calls == 2 && r.URL.Query().Get("after") != "cursor-2" {
			t.Fatalf("expected after=cursor-2, got %q", r.URL.Query().Get("after"))
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(safetyScoresV2PageResponse(calls))
	}))
	defer srv.Close()

	c := &Client{httpClient: srv.Client(), host: srv.URL, apiKey: "test-key"}
	start := time.Date(2026, 12, 1, 5, 0, 0, 0, time.FixedZone("UTC+5", 5*3600))
	end := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)

	got, err := c.GetDriverSafetyScoresV2(context.Background(), []string{"d1", "d2"}, start, end)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if calls != 2 || len(got) != 2 || got[0].DriverID != "d1" || got[0].DriverScore != 92 || len(got[0].Speeding) != 2 || got[1].DriverID != "d2" {
		t.Fatalf("unexpected scores (calls=%d): %+v", calls, got)
	}
}

func TestGetDriverSafetyScoresV2_OutageErrors(t *testing.T) {
	for _, code := range []int{http.StatusUnauthorized, http.StatusTooManyRequests, http.StatusInternalServerError} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(code)
			_, _ = w.Write([]byte("upstream error"))
		}))
		c := &Client{httpClient: srv.Client(), host: srv.URL, apiKey: "test-key"}
		_, err := c.GetDriverSafetyScoresV2(context.Background(), []string{"d1"}, time.Now().Add(-time.Hour), time.Now())
		srv.Close()
		if err == nil {
			t.Fatalf("expected error for HTTP %d", code)
		}
		if code == http.StatusUnauthorized {
			var ae *AuthError
			if !errors.As(err, &ae) {
				t.Fatalf("expected AuthError for 401, got %v", err)
			}
		}
	}
}

func TestGetDriverEfficiencyStats_PaginationAndIdlePct(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.URL.Path != "/fleet/reports/drivers/fuel-energy" {
			t.Fatalf("unexpected path: %s", r.URL.Path)
		}
		var resp DriverEfficiencyResponse
		if calls == 1 {
			resp.Data.DriverReports = []DriverEfficiencyStat{
				{
					DriverID:                  "d1",
					TotalDriveTimeDurationMs:  80000,
					TotalIdleTimeDurationMs:   20000,
					TotalDistanceDrivenMeters: 160934,
				},
			}
			resp.Pagination = Pagination{HasNextPage: true, EndCursor: "eff-2"}
		} else {
			resp.Data.DriverReports = []DriverEfficiencyStat{
				{
					DriverID:                 "d2",
					TotalDriveTimeDurationMs: 90000,
					TotalIdleTimeDurationMs:  10000,
				},
			}
			resp.Pagination = Pagination{HasNextPage: false}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	}))
	defer srv.Close()

	c := &Client{httpClient: srv.Client(), host: srv.URL, apiKey: "test-key"}
	got, err := c.GetDriverEfficiencyStats(context.Background(), []string{"d1", "d2"}, time.Now().Add(-24*time.Hour), time.Now())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 stats, got %d", len(got))
	}
	if got[0].EngineIdlePct() != 20.0 {
		t.Fatalf("expected 20.0%% idle, got %v", got[0].EngineIdlePct())
	}
	if got[1].EngineIdlePct() != 10.0 {
		t.Fatalf("expected 10.0%% idle, got %v", got[1].EngineIdlePct())
	}
}
