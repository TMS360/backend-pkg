package rcproc

import (
	"encoding/json"
	"testing"
)

func TestRateConResponseUnmarshalLotFields(t *testing.T) {
	raw := `{
		"equipment": {
			"type": "Power Only",
			"type_normalized": "power_only",
			"team_required": true,
			"forbids_live_load": true,
			"power_only_requirements": {
				"trailer_number": "TRFX-8842",
				"trailer_type": "dry_van",
				"trailer_length_feet": 53,
				"trailer_condition": "loaded"
			}
		},
		"stops": [
			{"type": "pickup", "stop_number": 1, "loading_type": "drop_and_hook"},
			{"type": "delivery", "stop_number": 2, "loading_type": "live"}
		]
	}`

	var resp RateConResponse
	if err := json.Unmarshal([]byte(raw), &resp); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if resp.Equipment.ForbidsLiveLoad == nil || !*resp.Equipment.ForbidsLiveLoad {
		t.Fatalf("expected forbids_live_load=true, got %v", resp.Equipment.ForbidsLiveLoad)
	}
	if resp.Equipment.PowerOnlyRequirements == nil {
		t.Fatal("expected power_only_requirements to be populated")
	}
	if got := resp.Equipment.PowerOnlyRequirements.TrailerNumber; got == nil || *got != "TRFX-8842" {
		t.Fatalf("expected trailer_number=TRFX-8842, got %v", got)
	}
	if len(resp.Stops) != 2 {
		t.Fatalf("expected 2 stops, got %d", len(resp.Stops))
	}
	if got := resp.Stops[0].LoadingType; got == nil || *got != "drop_and_hook" {
		t.Fatalf("expected stop 0 loading_type=drop_and_hook, got %v", got)
	}
	if got := resp.Stops[1].LoadingType; got == nil || *got != "live" {
		t.Fatalf("expected stop 1 loading_type=live, got %v", got)
	}
}
