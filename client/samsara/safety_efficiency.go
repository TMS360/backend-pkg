package samsara

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DriverEfficiencyStat holds one driver's eco-driving efficiency metrics from
// Samsara's Driver Fuel & Energy efficiency report.
type DriverEfficiencyStat struct {
	DriverID                    string  `json:"driverId"`
	DriverName                  string  `json:"driverName,omitempty"`
	TotalDriveTimeDurationMs    int64   `json:"totalDriveTimeDurationMs"`
	TotalIdleTimeDurationMs     int64   `json:"totalIdleTimeDurationMs"`
	TotalDistanceDrivenMeters   float64 `json:"totalDistanceDrivenMeters"`
	TotalFuelConsumedMl         float64 `json:"totalFuelConsumedMl"`
	OverSpeedDurationMs         int64   `json:"overSpeedDurationMs"`
	GreenBandDrivingDurationMs  int64   `json:"greenBandDrivingDurationMs"`
	AnticipationBrakeEventCount int64   `json:"anticipationBrakeEventCount"`
}

// EngineIdlePct returns idle time as a percentage of total active engine time
// (drive + idle), clamped to [0, 100].
func (s DriverEfficiencyStat) EngineIdlePct() float64 {
	total := s.TotalDriveTimeDurationMs + s.TotalIdleTimeDurationMs
	if total <= 0 || s.TotalIdleTimeDurationMs <= 0 {
		return 0
	}
	pct := (float64(s.TotalIdleTimeDurationMs) / float64(total)) * 100.0
	if pct > 100 {
		return 100
	}
	return pct
}

// DriverEfficiencyResponse decodes a paginated Samsara Driver Efficiency page.
type DriverEfficiencyResponse struct {
	Data struct {
		DriverReports []DriverEfficiencyStat `json:"driverReports"`
	} `json:"data"`
	Pagination Pagination `json:"pagination"`
}

// GetDriverSafetyScoresV2 fetches Samsara v2 driver safety scores from
// GET /safety-scores/drivers with RFC3339 UTC bounds and cursor pagination.
func (c *Client) GetDriverSafetyScoresV2(
	ctx context.Context,
	driverIDs []string,
	startTime, endTime time.Time,
) ([]DriverSafetyScoreV2, error) {
	var all []DriverSafetyScoreV2
	cursor := ""

	for {
		path := buildDriverWindowPath("/safety-scores/drivers", "startTime", "endTime", driverIDs, startTime, endTime, cursor)
		page, err := c.fetchSafetyScoresV2Page(ctx, path)
		if err != nil {
			return nil, err
		}
		all = append(all, page.Data...)
		if !page.Pagination.HasNextPage || page.Pagination.EndCursor == "" {
			break
		}
		cursor = page.Pagination.EndCursor
	}
	return all, nil
}

func (c *Client) fetchSafetyScoresV2Page(ctx context.Context, path string) (*DriverSafetyScoresResponse, error) {
	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("fetch samsara safety scores v2: %w", err)
	}
	defer resp.Body.Close()

	var out DriverSafetyScoresResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode samsara safety scores v2: %w", err)
	}
	return &out, nil
}

// GetDriverEfficiencyStats fetches Samsara driver fuel & eco-driving efficiency
// stats from GET /fleet/reports/drivers/fuel-energy with RFC3339 UTC bounds and
// cursor pagination.
func (c *Client) GetDriverEfficiencyStats(
	ctx context.Context,
	driverIDs []string,
	startTime, endTime time.Time,
) ([]DriverEfficiencyStat, error) {
	var all []DriverEfficiencyStat
	cursor := ""

	for {
		path := buildDriverWindowPath("/fleet/reports/drivers/fuel-energy", "startDate", "endDate", driverIDs, startTime, endTime, cursor)
		page, err := c.fetchDriverEfficiencyPage(ctx, path)
		if err != nil {
			return nil, err
		}
		all = append(all, page.Data.DriverReports...)
		if !page.Pagination.HasNextPage || page.Pagination.EndCursor == "" {
			break
		}
		cursor = page.Pagination.EndCursor
	}
	return all, nil
}

func (c *Client) fetchDriverEfficiencyPage(ctx context.Context, path string) (*DriverEfficiencyResponse, error) {
	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return nil, fmt.Errorf("fetch samsara driver efficiency: %w", err)
	}
	defer resp.Body.Close()

	var out DriverEfficiencyResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, fmt.Errorf("decode samsara driver efficiency: %w", err)
	}
	return &out, nil
}

func buildDriverWindowPath(
	endpoint, startKey, endKey string,
	driverIDs []string,
	startTime, endTime time.Time,
	cursor string,
) string {
	params := url.Values{}
	params.Set(startKey, startTime.UTC().Format(time.RFC3339))
	params.Set(endKey, endTime.UTC().Format(time.RFC3339))
	if len(driverIDs) > 0 {
		params.Set("driverIds", strings.Join(driverIDs, ","))
	}
	if cursor != "" {
		params.Set("after", cursor)
	}
	return endpoint + "?" + params.Encode()
}
