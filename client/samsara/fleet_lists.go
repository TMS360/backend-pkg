package samsara

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// fleetListPageLimit is the largest page Samsara gives for /fleet/vehicles and
// /fleet/trailers.
const fleetListPageLimit = 512

// LooseYear is a model year Samsara may send as a string ("2019") or a number.
// Anything else reads as 0.
type LooseYear int

// UnmarshalJSON accepts "2019", 2019, "" and null.
func (y *LooseYear) UnmarshalJSON(raw []byte) error {
	text := strings.Trim(strings.TrimSpace(string(raw)), `"`)
	n, err := strconv.Atoi(strings.TrimSpace(text))
	if err != nil {
		*y = 0
		return nil
	}
	*y = LooseYear(n)
	return nil
}

// TrailerInfo is one trailer of GET /fleet/trailers. Trailers have no VIN.
type TrailerInfo struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	SerialNumber string `json:"trailerSerialNumber"`
	LicensePlate string `json:"licensePlate"`
	Notes        string `json:"notes"`
}

type trailerListResponse struct {
	Data       []TrailerInfo `json:"data"`
	Pagination Pagination    `json:"pagination,omitempty"`
}

// ReadVehiclePages reads every page of /fleet/vehicles. When a page fails it
// returns the vehicles of the pages read before it together with the error,
// so the caller can tell an incomplete list from an empty one.
func (c *Client) ReadVehiclePages(ctx context.Context) ([]VehicleInfo, error) {
	return readFleetPages(ctx, func(cursor string) ([]VehicleInfo, Pagination, error) {
		var page VehicleListResponse
		err := c.getJSON(ctx, fleetListPath("/fleet/vehicles", cursor), &page)
		return page.Data, page.Pagination, err
	})
}

// ReadTrailerPages reads every page of /fleet/trailers, with the same partial
// answer on a failed page as ReadVehiclePages.
func (c *Client) ReadTrailerPages(ctx context.Context) ([]TrailerInfo, error) {
	return readFleetPages(ctx, func(cursor string) ([]TrailerInfo, Pagination, error) {
		var page trailerListResponse
		err := c.getJSON(ctx, fleetListPath("/fleet/trailers", cursor), &page)
		return page.Data, page.Pagination, err
	})
}

func readFleetPages[T any](ctx context.Context, page func(cursor string) ([]T, Pagination, error)) ([]T, error) {
	var all []T
	cursor := ""
	for {
		if err := ctx.Err(); err != nil {
			return all, err
		}
		rows, next, err := page(cursor)
		if err != nil {
			return all, err
		}
		all = append(all, rows...)
		if !next.HasNextPage || next.EndCursor == "" {
			return all, nil
		}
		cursor = next.EndCursor
	}
}

func fleetListPath(base, cursor string) string {
	q := url.Values{}
	q.Set("limit", strconv.Itoa(fleetListPageLimit))
	if cursor != "" {
		q.Set("after", cursor)
	}
	return base + "?" + q.Encode()
}

// getJSON makes one GET and decodes the body into out.
func (c *Client) getJSON(ctx context.Context, path string, out any) (err error) {
	resp, err := c.doRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	defer func() {
		if closeErr := resp.Body.Close(); closeErr != nil && err == nil {
			err = fmt.Errorf("close response body: %w", closeErr)
		}
	}()
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode %s: %w", path, err)
	}
	return nil
}
