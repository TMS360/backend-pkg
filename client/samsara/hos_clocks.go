package samsara

import "context"

// HOSClockDriver identifies the driver inside a GET /fleet/hos/clocks entry.
type HOSClockDriver struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	ExternalIDs map[string]string `json:"externalIds,omitempty"`
}

// HOSClockDutyStatus holds the driver's current HOS duty status.
type HOSClockDutyStatus struct {
	HOSStatusType HOSStatusType `json:"hosStatusType"`
}

// HOSBreakClock holds the remaining time until a mandatory rest break.
type HOSBreakClock struct {
	TimeUntilBreakDurationMs int64 `json:"timeUntilBreakDurationMs"`
}

// HOSDriveClock holds the remaining driving time in the current shift.
type HOSDriveClock struct {
	DriveRemainingDurationMs int64 `json:"driveRemainingDurationMs"`
}

// HOSShiftClock holds the remaining on-duty shift window.
type HOSShiftClock struct {
	ShiftRemainingDurationMs int64 `json:"shiftRemainingDurationMs"`
}

// HOSCycleClock holds the remaining cycle hours (e.g. 70h/8d).
type HOSCycleClock struct {
	CycleRemainingDurationMs int64  `json:"cycleRemainingDurationMs"`
	CycleTomorrowDurationMs  int64  `json:"cycleTomorrowDurationMs"`
	CycleStartedAtTime       string `json:"cycleStartedAtTime,omitempty"`
}

// HOSClocks groups the four pre-computed remaining HOS clocks from Samsara.
type HOSClocks struct {
	Break *HOSBreakClock `json:"break,omitempty"`
	Drive *HOSDriveClock `json:"drive,omitempty"`
	Shift *HOSShiftClock `json:"shift,omitempty"`
	Cycle *HOSCycleClock `json:"cycle,omitempty"`
}

// HOSViolations holds active HOS violation overrun durations reported by Samsara.
type HOSViolations struct {
	CycleViolationDurationMs        int64 `json:"cycleViolationDurationMs"`
	ShiftDrivingViolationDurationMs int64 `json:"shiftDrivingViolationDurationMs"`
}

// HOSClockEntry is one driver's live HOS clock snapshot from GET /fleet/hos/clocks.
type HOSClockEntry struct {
	Driver            HOSClockDriver      `json:"driver"`
	CurrentDutyStatus *HOSClockDutyStatus `json:"currentDutyStatus,omitempty"`
	Clocks            *HOSClocks          `json:"clocks,omitempty"`
	Violations        *HOSViolations      `json:"violations,omitempty"`
}

type hosClocksResponse struct {
	Data       []HOSClockEntry `json:"data"`
	Pagination Pagination      `json:"pagination,omitempty"`
}

// GetHOSClocks fetches live pre-computed HOS remaining clocks for all drivers
// in the Samsara organization using GET /fleet/hos/clocks with cursor pagination.
func (c *Client) GetHOSClocks(ctx context.Context) ([]HOSClockEntry, error) {
	return readFleetPages(ctx, func(cursor string) ([]HOSClockEntry, Pagination, error) {
		var page hosClocksResponse
		err := c.getJSON(ctx, fleetListPath("/fleet/hos/clocks", cursor), &page)
		return page.Data, page.Pagination, err
	})
}
