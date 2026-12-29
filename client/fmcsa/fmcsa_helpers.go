package fmcsa

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"

	"github.com/TMS360/backend-pkg/middleware"
)

func (c *client) executeSearch(ctx context.Context, entityType string, params SearchParams) (*SearchResponse, error) {
	req, err := c.prepareReq(ctx, entityType, params)
	if err != nil {
		return nil, err
	}

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("fmcsa api call failed: %w", err)
	}
	defer resp.Body.Close()

	bodyBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("failed to read response body: %w", err)
	}

	// --- LOGGING ---
	fmt.Printf("Fmcsa Status: %s\n", resp.Status)
	fmt.Printf("Fmcsa Body: %s\n", string(bodyBytes))

	if resp.StatusCode > 300 {
		return nil, c.handleAPIError(ctx, resp.StatusCode, bodyBytes)
	}

	var searchResp SearchResponse
	if err := json.Unmarshal(bodyBytes, &searchResp); err != nil {
		return nil, fmt.Errorf("failed to decode fmcsa response: %w", err)
	}
	return &searchResp, nil
}

func (c *client) prepareReq(ctx context.Context, entityType string, params SearchParams) (*http.Request, error) {
	fmt.Println("Searching FMCSA for company: ", url.PathEscape(params.Query))
	reqURL, err := url.Parse(fmt.Sprintf("%s/api/v1/%s", c.baseURL, entityType))
	if err != nil {
		return nil, fmt.Errorf("failed to parse URL: %w", err)
	}

	q := reqURL.Query()
	q.Add("q", params.Query)
	q.Add("limit", strconv.Itoa(params.Limit))
	q.Add("offset", strconv.Itoa(params.Offset))
	q.Add("active_only", strconv.FormatBool(params.ActiveOnly))
	reqURL.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	if err := c.setAuthToken(ctx, req); err != nil {
		return nil, fmt.Errorf("failed to set auth token: %w", err)
	}

	return req, nil
}

func (c *client) setAuthToken(ctx context.Context, req *http.Request) error {
	// Option A: Explicit System Override
	if isSystemAuth(ctx) {
		if c.systemAPIKey == "" {
			return fmt.Errorf("system API key is not configured on the client")
		}
		req.Header.Set("X-API-Key", c.systemAPIKey)
		return nil
	}

	actor, err := middleware.GetActor(ctx)
	if err != nil {
		return fmt.Errorf("failed to get actor from context: %w", err)
	}

	if actor.Token == nil {
		return fmt.Errorf("no auth token found in context")
	}

	req.Header.Set("Authorization", "Bearer "+*actor.Token)
	return nil
}

// handleAPIError turns an FMCSA error answer into an error that names the
// status only. The raw answer carries a new request id on every call, so it goes
// to the log and not into the text. Callers match on "unexpected status 5xx" to
// tell an outage from an unknown company: keep those words.
func (c *client) handleAPIError(ctx context.Context, status int, bodyBytes []byte) error {
	slog.WarnContext(ctx, "fmcsa api returned an error", "status", status, "body", string(bodyBytes))

	switch status {
	case http.StatusUnprocessableEntity: // 422
		var errResp HTTPValidationError
		if err := json.Unmarshal(bodyBytes, &errResp); err == nil && len(errResp.Detail) > 0 && errResp.Detail[0].Msg != "" {
			return fmt.Errorf("validation error (status 422): %s", errResp.Detail[0].Msg)
		}
		return errors.New("validation error (status 422): unknown details")

	case http.StatusBadRequest: // 400
		return errors.New("bad request (status 400)")

	default:
		return fmt.Errorf("api returned unexpected status %d", status)
	}
}

func isSystemAuth(ctx context.Context) bool {
	val, ok := ctx.Value(authModeKey{}).(bool)
	return ok && val
}
