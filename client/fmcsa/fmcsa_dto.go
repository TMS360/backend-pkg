package fmcsa

import (
	"log/slog"
	"strings"
	"unicode"
)

// SearchParams encapsulates query arguments for clean API usage.
type SearchParams struct {
	Query      string
	Limit      int
	Offset     int
	ActiveOnly bool
}

type SearchResponse struct {
	Query         string    `json:"query"`
	SearchType    string    `json:"search_type"`
	Count         int       `json:"count"`
	Results       []*Result `json:"results"`
	DataAvailable bool      `json:"data_available"`
}

type Result struct {
	DotNumber        int     `json:"dot_number"`
	LegalName        string  `json:"legal_name"`
	DbaName          string  `json:"dba_name"`
	EntityType       string  `json:"entity_type"`
	OperatingStatus  *string `json:"operating_status"`
	Phone            string  `json:"phone"`
	PhyStreet        string  `json:"phy_street"`
	PhyCity          string  `json:"phy_city"`
	PhyState         string  `json:"phy_state"`
	PhyZip           string  `json:"phy_zip"`
	PhyCountry       string  `json:"phy_country"`
	MailStreet       string  `json:"mail_street"`
	MailCity         string  `json:"mail_city"`
	MailState        string  `json:"mail_state"`
	MailZip          string  `json:"mail_zip"`
	MailCountry      string  `json:"mail_country"`
	CarrierOperation string  `json:"carrier_operation"`
	Classdef         string  `json:"classdef"`
	PowerUnits       int     `json:"power_units"`
	TotalDrivers     int     `json:"total_drivers"`
	IsCarrier        bool    `json:"is_carrier"`
	IsBroker         bool    `json:"is_broker"`
	McNumber         string  `json:"mc_number"`
	FfNumber         string  `json:"ff_number"`

	// --- Fields added for Search API compatibility ---
	StatusCode *string  `json:"status_code,omitempty"`
	Score      *float64 `json:"score,omitempty"`

	// --- Fields added for Detail API compatibility ---
	AllowedToOperate  *bool   `json:"allowed_to_operate,omitempty"`
	OutOfServiceDate  *string `json:"out_of_service_date,omitempty"`
	LiveDataAvailable *bool   `json:"live_data_available,omitempty"`
}

// VerificationUnavailable reports whether the FMCSA live lookup for this result
// failed (LiveDataAvailable explicitly false) and therefore left the operating
// authority unknown (OperatingStatus nil). In that case the company is NOT proven
// unauthorized — the upstream simply could not be reached — so callers must treat
// it as retry-later, not as a rejection. Only the confirmed-unavailable case is
// caught here; a nil status WITH live data present remains a genuine no-authority.
func (result *Result) VerificationUnavailable() bool {
	return result.OperatingStatus == nil &&
		result.LiveDataAvailable != nil && !*result.LiveDataAvailable
}

// usdotStoppedStatuses mean the company may not operate at all, whatever it is.
var usdotStoppedStatuses = map[string]struct{}{
	"OUT OF SERVICE": {},
	"NOT ACTIVE":     {},
	"INACTIVE":       {},
}

// noAuthorityStatuses mean the company has no active operating authority. With
// usdotStoppedStatuses it matches the office screen's block list (frontend,
// create-broker/operating-status.ts).
var noAuthorityStatuses = map[string]struct{}{
	"NO ACTIVE AUTHORITY": {},
	"NO AUTHORITY":        {},
	"NOT AUTHORIZED":      {},
}

// normalizeStatus makes two spellings of one operating status equal: case,
// hyphens, underscores and extra spaces do not count. Nil gives "".
func normalizeStatus(status *string) string {
	if status == nil {
		return ""
	}
	return strings.Join(strings.FieldsFunc(strings.ToUpper(*status), func(r rune) bool {
		return r == '-' || r == '_' || unicode.IsSpace(r)
	}), " ")
}

// HasNoAuthority reports whether an operating status says that the company has
// no active operating authority. A blank or unknown status says nothing: see
// AuthorityUnknown.
func HasNoAuthority(status *string) bool {
	normalized := normalizeStatus(status)
	_, stopped := usdotStoppedStatuses[normalized]
	_, none := noAuthorityStatuses[normalized]
	return stopped || none
}

// AuthorityUnknown reports whether the answer leaves open if a broker has
// active operating authority: the status is blank, is a value this package does
// not know, or is only the USDOT status ("ACTIVE"), which is what comes back
// when the authority records could not be read. The caller should say "try
// later". A company that may not operate is refused, not unknown. Other entity
// types do not need the authority, so nothing is unknown for them.
func (result *Result) AuthorityUnknown(entityType string) bool {
	if !isBroker(entityType) || result.mayNotOperate() || HasNoAuthority(result.OperatingStatus) {
		return false
	}
	return !strings.HasPrefix(normalizeStatus(result.OperatingStatus), "AUTHORIZED")
}

// IsValidFor is IsValid plus the rule of the entity type: a broker needs active
// operating authority. A carrier does not: one that works inside a single state
// runs on an active USDOT without it.
func (result *Result) IsValidFor(entityType string) bool {
	if !result.IsValid() {
		return false
	}
	return !isBroker(entityType) ||
		(!HasNoAuthority(result.OperatingStatus) && !result.AuthorityUnknown(entityType))
}

func isBroker(entityType string) bool {
	return strings.EqualFold(strings.TrimSpace(entityType), "broker")
}

// mayNotOperate is true for every kind of company FMCSA has stopped.
func (result *Result) mayNotOperate() bool {
	_, stopped := usdotStoppedStatuses[normalizeStatus(result.OperatingStatus)]
	return stopped || (result.AllowedToOperate != nil && !*result.AllowedToOperate)
}

func (result *Result) IsValid() bool {
	if result.OperatingStatus == nil || normalizeStatus(result.OperatingStatus) == "NOT AUTHORIZED" {
		slog.Error("FMCSA result is not authorized", "DOT", result.DotNumber, "MC", result.McNumber)
		return false
	}

	if result.mayNotOperate() {
		slog.Error("FMCSA result is not allowed to operate", "DOT", result.DotNumber, "MC", result.McNumber)
		return false
	}

	return true
}

// CheckIsCarrier strictly verifies if the company operates as a carrier.
func (result *Result) CheckIsCarrier() bool {
	if result.IsCarrier {
		return true
	}
	return strings.Contains(strings.ToLower(result.EntityType), "carrier")
}

// CheckIsBroker strictly verifies if the company operates as a broker.
func (result *Result) CheckIsBroker() bool {
	if result.IsBroker {
		return true
	}
	return strings.Contains(strings.ToLower(result.EntityType), "broker")
}

// CheckIs strictly verifies if the company operates as the specified entity type (e.g., "carrier", "broker").
func (result *Result) CheckIs(entityType string) bool {
	entityType = strings.ToLower(strings.TrimSpace(entityType))
	switch entityType {
	case "carrier":
		return result.CheckIsCarrier()
	case "broker":
		return result.CheckIsBroker()
	default:
		slog.Warn("Unknown entity type for CheckIs", "entity_type", entityType)
		return false
	}
}

type HTTPValidationError struct {
	Detail []ValidationErrorDetail `json:"detail"`
}

type ValidationErrorDetail struct {
	Loc   []any          `json:"loc"`
	Msg   string         `json:"msg"`
	Type  string         `json:"type"`
	Input any            `json:"input,omitempty"`
	Ctx   map[string]any `json:"ctx,omitempty"`
}
