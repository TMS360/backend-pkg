package googlemaps

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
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

// maxGoogleMessage caps any text from Google before it is logged or shown.
const maxGoogleMessage = 300

// minKeyEcho is the shortest run of the key that redactKey blanks. Any 8 or more
// characters in a row that also appear in the key, in any letter case, count as
// an echo of it (a full key, a prefix, a suffix or a middle part). Shorter runs
// are left alone so ordinary words survive; the shared "AIzaSy" prefix is 6.
const minKeyEcho = 8

// statusUnknown replaces any body status outside Google's documented set, so a
// status can never carry text of Google's (or the key) into a log or a message.
const statusUnknown = "UNKNOWN"

// serverIP matches the "Request received from IP address …" clause Google adds to
// an IP-restriction refusal. Our outbound address is not static and is no use to
// an admin, so it is kept in the log line but cut from the text shown.
var serverIP = regexp.MustCompile(`(?i)\bIP address [0-9a-f:.]+`)

// TestError is TestConnection's answer when Google did not accept the probe.
// Status is always one of Google's documented statuses (or UNKNOWN); Message is
// Google's own error_message with the key, control characters and our server's
// IP removed, safe to log and to show. A key refusal unwraps to
// ErrInvalidCredentials, so a caller that only knows that sentinel keeps working.
type TestError struct {
	Reason  TestReason
	Status  string // Google's body status (REQUEST_DENIED, …); empty when there was no body
	Message string
	Err     error
}

func (e *TestError) Error() string {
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
// A body that is not JSON is logged as an UNKNOWN status, not as ok.
func (c *Client) readAnswer(body []byte) bodyAnswer {
	var a bodyAnswer
	if err := json.Unmarshal(body, &a); err != nil {
		return bodyAnswer{Status: statusUnknown}
	}
	return c.answerOf(a.Status, a.ErrorMessage)
}

// answerOf keeps a documented status and the redacted, capped message.
func (c *Client) answerOf(status, errorMessage string) bodyAnswer {
	return bodyAnswer{Status: knownStatus(status), ErrorMessage: c.redactKey(errorMessage)}
}

// knownStatus passes Google's documented body statuses through and turns
// anything else into UNKNOWN.
func knownStatus(status string) string {
	switch status {
	case "", statusOK, statusZeroResults, statusRequestDenied, statusOverLimit,
		statusOverDaily, statusInvalidReq, statusUnknownError:
		return status
	default:
		return statusUnknown
	}
}

// redactKey cleans any text from Google before it is logged or returned: echoes
// of the key are blanked (minKeyEcho), C0 control characters and DEL become
// spaces, and the result is cut to maxGoogleMessage runes.
func (c *Client) redactKey(s string) string {
	s = blankKeyEchoes(s, c.apiKey)
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > maxGoogleMessage {
		s = string(r[:maxGoogleMessage]) + "…"
	}
	return s
}

// blankKeyEchoes marks every place where a minKeyEcho-long piece of the key
// appears in s (ASCII case ignored), then replaces each marked run with "[key]".
// Overlapping pieces join up, so any longer echo is blanked whole.
func blankKeyEchoes(s, key string) string {
	if len(key) < minKeyEcho || len(s) < minKeyEcho {
		return s
	}
	ls, lk := asciiLower(s), asciiLower(key)
	marked := make([]bool, len(s))
	for j := 0; j+minKeyEcho <= len(lk); j++ {
		piece := lk[j : j+minKeyEcho]
		for from := 0; ; {
			i := strings.Index(ls[from:], piece)
			if i < 0 {
				break
			}
			for k := from + i; k < from+i+minKeyEcho; k++ {
				marked[k] = true
			}
			from += i + 1
		}
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		switch {
		case !marked[i]:
			b.WriteByte(s[i])
		case i == 0 || !marked[i-1]:
			b.WriteString("[key]")
		}
	}
	return b.String()
}

// asciiLower lowers ASCII letters only, so byte offsets stay the same as in s.
func asciiLower(s string) string {
	b := []byte(s)
	for i, ch := range b {
		if ch >= 'A' && ch <= 'Z' {
			b[i] = ch + 'a' - 'A'
		}
	}
	return string(b)
}

// shownMessage is Google's (already redacted) message as an admin may see it:
// our server's IP address is cut out.
func shownMessage(msg string) string {
	return serverIP.ReplaceAllString(msg, "our server")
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
		return &TestError{Reason: ReasonUnavailable, Message: "Google could not be reached", Err: err}
	}
}

// testAnswerError maps Google's body status, then its documented error_message
// wording, to a TestReason. It is deterministic: same answer, same reason.
func testAnswerError(a bodyAnswer) error {
	if isAnswer(a.Status) {
		return nil
	}
	reason := answerReason(a)
	e := &TestError{Reason: reason, Status: a.Status, Message: shownMessage(a.ErrorMessage)}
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
	case mentionsBilling(msg):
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

// limitReason reads OVER_QUERY_LIMIT / OVER_DAILY_LIMIT. Google's usual answer
// for a project without billing is OVER_QUERY_LIMIT with "...verify your project
// has an active billing account", so a billing mention wins over the quota.
func limitReason(msg string) TestReason {
	switch {
	case mentionsBilling(msg):
		return ReasonBillingDisabled
	case strings.Contains(msg, "api key is invalid"),
		strings.Contains(msg, "api key is missing"):
		return ReasonInvalidKey
	default:
		return ReasonQuotaExceeded
	}
}

// mentionsBilling reports Google's two billing wordings: "You must enable
// Billing…" and "…verify your project has an active billing account".
func mentionsBilling(msg string) bool {
	return strings.Contains(msg, "enable billing") || strings.Contains(msg, "billing account")
}
