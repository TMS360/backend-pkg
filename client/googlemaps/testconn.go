package googlemaps

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
)

// TestReason says why Google refused the Settings "Test connection" probe
// (DEV-4780). The names follow the Gemini key check in backend-rc-processor
// (DEV-3307 / DEV-4251): an invalid key, a usage limit and "Google is down" are
// different problems with different fixes, and only the first is a wrong key.
type TestReason string

const (
	ReasonInvalidKey      TestReason = "invalid_key"      // wrong, expired or missing key
	ReasonKeyRestricted   TestReason = "key_restricted"   // referer, IP or app restriction blocks a server call
	ReasonAPINotEnabled   TestReason = "api_not_enabled"  // Geocoding API off for the project, or left out of the key's API restrictions
	ReasonBillingDisabled TestReason = "billing_disabled" // no billing account on the Google Cloud project
	ReasonQuotaExceeded   TestReason = "quota_exceeded"   // OVER_QUERY_LIMIT / OVER_DAILY_LIMIT about a quota
	ReasonDenied          TestReason = "denied"           // REQUEST_DENIED with wording we do not know
	ReasonUnavailable     TestReason = "unavailable"      // network error, non-2xx answer, UNKNOWN_ERROR
	ReasonUnexpected      TestReason = "unexpected"       // INVALID_REQUEST or a status we do not know: our probe, not the key
)

// maxGoogleMessage caps Google's error_message before it is logged or shown.
const maxGoogleMessage = 300

// TestError is TestConnection's answer when Google did not accept the probe.
// Message is Google's own error_message with the key blanked; it is safe to log
// and to show. A key refusal unwraps to ErrInvalidCredentials, so a caller that
// only knows that sentinel keeps working.
type TestError struct {
	Reason  TestReason
	Status  string // Google's body status (REQUEST_DENIED, …); empty when there was no body
	Message string
	Err     error
}

func (e *TestError) Error() string {
	if e.Err != nil && e.Reason == ReasonUnavailable {
		return fmt.Sprintf("googlemaps: test connection %s: %v", e.Reason, e.Err)
	}
	return fmt.Sprintf("googlemaps: test connection %s (%s): %s", e.Reason, e.Status, e.Message)
}

func (e *TestError) Unwrap() error { return e.Err }

// bodyAnswer is Google's status and error_message from a 2xx body. Routes v2
// bodies carry neither, so both stay empty there.
type bodyAnswer struct {
	Status       string `json:"status"`
	ErrorMessage string `json:"error_message"`
}

// readAnswer reads Google's status from a 2xx body for the google_call log line.
// A body it cannot decode logs as no status, as before.
func (c *Client) readAnswer(body []byte) bodyAnswer {
	var a bodyAnswer
	if err := json.Unmarshal(body, &a); err != nil {
		return bodyAnswer{}
	}
	a.ErrorMessage = c.redactKey(a.ErrorMessage)
	return a
}

// redactKey blanks the key (plain and query-escaped) in text from Google and cuts
// it to maxGoogleMessage runes. Google does not echo the key today; this keeps it
// that way if it ever does.
func (c *Client) redactKey(s string) string {
	if c.apiKey != "" {
		s = strings.ReplaceAll(s, c.apiKey, "[key]")
		s = strings.ReplaceAll(s, url.QueryEscape(c.apiKey), "[key]")
	}
	if r := []rune(s); len(r) > maxGoogleMessage {
		s = string(r[:maxGoogleMessage]) + "…"
	}
	return s
}

// isAnswer reports a body status that means Google answered the question.
func isAnswer(status string) bool {
	return status == "" || status == statusOK || status == statusZeroResults
}

// isDenial reports a body status that means Google refused the key itself.
func isDenial(status string) bool {
	return status == statusRequestDenied || status == statusOverLimit || status == statusOverDaily
}

// testRequestError maps a probe that got no usable body. A real 401/403 stays
// ErrInvalidCredentials and a timeout or cancel stays as it is, so callers still
// see context.DeadlineExceeded; anything else means Google was not reachable.
func testRequestError(ctx context.Context, err error) error {
	switch {
	case IsAuthError(err):
		return ErrInvalidCredentials
	case ctx.Err() != nil:
		return err
	default:
		return &TestError{Reason: ReasonUnavailable, Err: err}
	}
}

// testAnswerError maps Google's body status, then its documented error_message
// wording, to a TestReason. It is deterministic: same answer, same reason.
func testAnswerError(a bodyAnswer) error {
	if isAnswer(a.Status) {
		return nil
	}
	reason := answerReason(a)
	e := &TestError{Reason: reason, Status: a.Status, Message: a.ErrorMessage}
	if reason != ReasonUnavailable && reason != ReasonUnexpected {
		e.Err = ErrInvalidCredentials
	}
	return e
}

func answerReason(a bodyAnswer) TestReason {
	msg := strings.ToLower(a.ErrorMessage)
	switch a.Status {
	case statusRequestDenied:
		return deniedReason(msg)
	case statusOverLimit, statusOverDaily:
		return limitReason(msg)
	case statusUnknownError:
		return ReasonUnavailable
	default: // INVALID_REQUEST and any status Google adds later
		return ReasonUnexpected
	}
}

// deniedReason reads REQUEST_DENIED's error_message. Order matters: the
// restriction text "not authorized to use this API key" also contains the
// API-off text "not authorized to use this API".
func deniedReason(msg string) TestReason {
	switch {
	case strings.Contains(msg, "referer restrictions"),
		strings.Contains(msg, "not authorized to use this api key"):
		return ReasonKeyRestricted
	case strings.Contains(msg, "enable billing"):
		return ReasonBillingDisabled
	case strings.Contains(msg, "not authorized to use this api"),
		strings.Contains(msg, "not authorized to use this service"),
		strings.Contains(msg, "not activated"),
		strings.Contains(msg, "has not been used"),
		strings.Contains(msg, "is disabled"):
		return ReasonAPINotEnabled
	case strings.Contains(msg, "api key is invalid"),
		strings.Contains(msg, "api key is expired"),
		strings.Contains(msg, "api key not valid"),
		strings.Contains(msg, "must use an api key"):
		return ReasonInvalidKey
	default:
		return ReasonDenied
	}
}

// limitReason reads OVER_QUERY_LIMIT / OVER_DAILY_LIMIT. Google uses both for a
// project without billing, and its quota text mentions billing too, so only the
// explicit "enable billing" wording counts as billing.
func limitReason(msg string) TestReason {
	switch {
	case strings.Contains(msg, "enable billing"):
		return ReasonBillingDisabled
	case strings.Contains(msg, "api key is invalid"),
		strings.Contains(msg, "api key is missing"):
		return ReasonInvalidKey
	default:
		return ReasonQuotaExceeded
	}
}
