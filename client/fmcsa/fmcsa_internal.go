package fmcsa

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/TMS360/backend-pkg/client/fmcsa/fmcsa_errors"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

var mcRegex = regexp.MustCompile(`^[0-9]+$`)

type FmcsaAPI interface {
	CheckCompanyByMC(ctx context.Context, mcNumber, entityType string) (*Result, error)
	CheckCompanyByDOT(ctx context.Context, dotNumber, entityType string) (*Result, error)
	GetCompany(ctx context.Context, dotNumber string) (*Result, error)
	VerifyCompany(ctx context.Context, dotNumber, entityType string) (*Result, error)
	SearchByDOT(ctx context.Context, dot, entityType string) (*Result, error)
	SearchByMC(ctx context.Context, mc, entityType string) (*Result, error)
	FetchFMCSAResults(ctx context.Context, query string, entityType string) ([]*Result, error)
	SearchBrokers(ctx context.Context, params SearchParams) (*SearchResponse, error)
	SearchCarriers(ctx context.Context, params SearchParams) (*SearchResponse, error)
}

type client struct {
	httpClient   *http.Client
	baseURL      string
	systemAPIKey string
}

// NewClient creates a clientExternal whose HTTP timeout is wide enough to let
// callers control deadlines via context.WithTimeout. FMCSA QCMobile can take
// 10-15s to respond for live company lookups; this cap is a safety net only.
func NewClient(baseURL string, systemAPIKey string) FmcsaAPI {
	return &client{
		baseURL:      baseURL,
		systemAPIKey: systemAPIKey,
		httpClient: &http.Client{
			Timeout: 90 * time.Second,
		},
	}
}

// 1. Define an unexported type for the context key to prevent collisions
type authModeKey struct{}

// WithSystemAuth wraps the context with a flag indicating system-level auth should be used
func WithSystemAuth(ctx context.Context) context.Context {
	return context.WithValue(ctx, authModeKey{}, true)
}

func (c *client) CheckCompanyByMC(ctx context.Context, mcNumber, entityType string) (*Result, error) {
	fmcsaData, err := c.SearchByMC(ctx, mcNumber, entityType)
	if err != nil || fmcsaData == nil {
		return nil, fmcsa_errors.NewMCVerificationError(400, mcNumber, err)
	}
	company, err := c.VerifyCompany(ctx, strconv.Itoa(fmcsaData.DotNumber), entityType)
	if err != nil {
		return nil, err
	}
	// Preserve the matched second/third MC returned by SearchByMC instead of
	// letting GetCompany(dotNumber) overwrite it with the stored primary MC
	// (DEV-5751).
	if fmcsaData.McNumber != "" {
		company.McNumber = fmcsaData.McNumber
	}
	return company, nil
}

func (c *client) CheckCompanyByDOT(ctx context.Context, dotNumber, entityType string) (*Result, error) {
	return c.VerifyCompany(ctx, dotNumber, entityType)
}

// VerifyCompany encapsulates shared fetching and validation logic.
func (c *client) VerifyCompany(ctx context.Context, dotNumber, entityType string) (*Result, error) {
	company, err := c.GetCompany(ctx, dotNumber)
	if err != nil || company == nil {
		return nil, fmcsa_errors.NewCompanyCheckError(400, dotNumber, err)
	}
	// FMCSA live data was unavailable (e.g. QCMobile 5xx/timeout): operating
	// authority is unknown, not invalid. Surface as retry-later so a degraded
	// upstream never falsely rejects a legitimate, active broker.
	if company.VerificationUnavailable() || company.AuthorityUnknown(entityType) {
		return nil, fmcsa_errors.NewCompanyVerificationUnavailableError(503)
	}
	if !company.IsValidFor(entityType) {
		return nil, noAuthError(company)
	}
	if !company.CheckIs(entityType) {
		return nil, fmcsa_errors.NewCompanyInvalidEntityError(400, entityType, company.EntityType)
	}
	return company, nil
}

// noAuthError keeps the name and the exact status, so a caller can show them.
func noAuthError(company *Result) error {
	err := fmcsa_errors.NewCompanyNoAuthError(400)
	err.LegalName = strings.TrimSpace(company.LegalName)
	if company.OperatingStatus != nil {
		err.OperatingStatus = strings.TrimSpace(*company.OperatingStatus)
	}
	return err
}

// GetCompany retrieves company details by DOT number. It returns nil if the company is not found.
func (c *client) GetCompany(ctx context.Context, dotNumber string) (*Result, error) {
	if err := c.validateDotNumber(dotNumber); err != nil {
		return nil, err
	}

	reqURL, err := url.Parse(fmt.Sprintf("%s/api/v1/companies/%s", c.baseURL, dotNumber))
	if err != nil {
		return nil, fmt.Errorf("failed to parse URL: %w", err)
	}

	q := reqURL.Query()
	q.Add("dot_number", dotNumber)
	reqURL.RawQuery = q.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}

	if err := c.setAuthToken(ctx, req); err != nil {
		return nil, fmt.Errorf("failed to set auth token: %w", err)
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

	var result Result
	if err := json.Unmarshal(bodyBytes, &result); err != nil {
		return nil, fmt.Errorf("failed to decode fmcsa response: %w", err)
	}
	return &result, nil
}

// SearchByDOT searches the FMCSA API and strictly filters in-memory for an exact DOT match.
func (c *client) SearchByDOT(ctx context.Context, dotNumber, entityType string) (*Result, error) {
	if err := c.validateDotNumber(dotNumber); err != nil {
		return nil, err
	}

	results, err := c.FetchFMCSAResults(ctx, dotNumber, entityType)
	if err != nil {
		return nil, err
	}

	if len(results) == 0 {
		return nil, nil // No match found, return nil without error
	}

	var result *Result
	for i := range results {
		resultDot := strconv.Itoa(results[i].DotNumber)
		if resultDot == dotNumber {
			result = results[i]
			return result, nil
		}
	}

	return nil, nil
}

// SearchByMC searches the FMCSA API and strictly filters in-memory for an exact MC match.
func (c *client) SearchByMC(ctx context.Context, mcNumber, entityType string) (*Result, error) {
	if err := c.validateMCNumber(mcNumber); err != nil {
		return nil, err
	}

	// Clean the input to purely numeric (e.g., "MC-12345" becomes "12345")
	cleanInputMC := strings.ReplaceAll(strings.ToUpper(mcNumber), "MC-", "")
	cleanInputMC = strings.ReplaceAll(cleanInputMC, "FF-", "")
	cleanInputMC = strings.ReplaceAll(cleanInputMC, "MX-", "")

	results, err := c.FetchFMCSAResults(ctx, cleanInputMC, entityType)
	if err != nil {
		return nil, err
	}

	if len(results) == 0 {
		return nil, nil // No match found, return nil without error
	}

	var result *Result
	for i := range results {
		// Clean the API result MC number for a safe, purely numeric comparison
		cleanResultMC := strings.ReplaceAll(strings.ToUpper(results[i].McNumber), "MC-", "")
		cleanResultMC = strings.ReplaceAll(cleanResultMC, "FF-", "")
		cleanResultMC = strings.ReplaceAll(cleanResultMC, "MX-", "")

		if cleanResultMC == cleanInputMC {
			result = results[i]
			return result, nil
		}
	}

	return nil, nil
}

// FetchFMCSAResults handles the core FMCSA API invocation and routing.
func (c *client) FetchFMCSAResults(ctx context.Context, query, entityType string) ([]*Result, error) {
	if entityType == "" || strings.TrimSpace(entityType) == "" {
		return nil, status.Error(codes.InvalidArgument, "entity type is required")
	}

	params := SearchParams{
		Query:      query,
		Limit:      20,
		Offset:     0,
		ActiveOnly: true,
	}

	var searchResults *SearchResponse
	var err error

	if entityType == "carrier" {
		searchResults, err = c.SearchCarriers(ctx, params)
	} else if entityType == "broker" {
		searchResults, err = c.SearchBrokers(ctx, params)
	} else {
		return nil, status.Error(codes.InvalidArgument, "entity type must be either 'carrier' or 'broker'")
	}

	if err != nil {
		return nil, fmt.Errorf("failed to search FMCSA for %s: %w", entityType, err)
	}

	if searchResults == nil || len(searchResults.Results) == 0 {
		return []*Result{}, nil
	}

	return searchResults.Results, nil
}

// SearchBrokers calls the FMCSA API to search for brokers based on the provided parameters
func (c *client) SearchBrokers(ctx context.Context, params SearchParams) (*SearchResponse, error) {
	return c.executeSearch(ctx, "brokers", params)
}

// SearchCarriers calls the FMCSA API to search for carriers based on the provided parameters
func (c *client) SearchCarriers(ctx context.Context, params SearchParams) (*SearchResponse, error) {
	return c.executeSearch(ctx, "carriers", params)
}

func (c *client) validateDotNumber(dot string) error {
	dot = strings.TrimSpace(dot)
	if dot == "" {
		return status.Error(codes.InvalidArgument, "DOT number cannot be empty")
	}

	if !mcRegex.MatchString(dot) {
		return errors.New("MC number must contain only integers")
	}

	return nil
}

func (c *client) validateMCNumber(mcNumber string) error {
	mcNumber = strings.TrimSpace(mcNumber)
	if mcNumber == "" {
		return status.Error(codes.InvalidArgument, "MC number cannot be empty")
	}

	if !mcRegex.MatchString(mcNumber) {
		return errors.New("MC number must contain only integers")
	}

	return nil
}
