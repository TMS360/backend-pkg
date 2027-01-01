package relaypayments

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
)

// WebhookHeaderSignature is the HTTP header Relay uses to sign webhook bodies.
const WebhookHeaderSignature = "X-Relay-Signature"

const (
	maxWebhookReplayWindow = 5 * time.Minute
	unixMillisThreshold    = 1_000_000_000_000
)

// WebhookEvent is the payload Relay POSTs to the customer's webhook URL.
type WebhookEvent struct {
	ID        string      `json:"id"`
	Category  string      `json:"category,omitempty"`
	Type      string      `json:"type"`   // "transaction"
	Action    string      `json:"action"` // "created"
	CreatedAt time.Time   `json:"created_at,omitempty"`
	Entity    Transaction `json:"entity"`
}

// VerifyWebhookSignature validates the X-Relay-Signature header against the
// raw request body using the company's Relay API key as the HMAC secret and
// enforces a ±5 minute timestamp replay window.
//
// The signature header format is "[timestamp]|[hex hmac-sha256]". The HMAC is
// computed over the concatenation of timestamp and body bytes. Comparison is
// constant-time. Returns false on any malformed, stale, or future input.
//
// See the "Webhooks (BETA)" section of the Relay TMS Fuel OpenAPI spec.
func VerifyWebhookSignature(body []byte, apiKey, signatureHeader string) bool {
	return VerifyWebhookSignatureAt(body, apiKey, signatureHeader, time.Now())
}

// VerifyWebhookSignatureAt validates the X-Relay-Signature header against the
// raw request body at the given reference time.
func VerifyWebhookSignatureAt(body []byte, apiKey, signatureHeader string, now time.Time) bool {
	if apiKey == "" || signatureHeader == "" {
		return false
	}
	parts := strings.SplitN(signatureHeader, "|", 2)
	if len(parts) != 2 {
		return false
	}
	timestamp, provided := parts[0], parts[1]
	if timestamp == "" || provided == "" {
		return false
	}
	ts, ok := parseWebhookTimestamp(timestamp)
	if !ok || !withinReplayWindow(ts, now) {
		return false
	}

	mac := hmac.New(sha256.New, []byte(apiKey))
	mac.Write([]byte(timestamp))
	mac.Write(body)
	expected := hex.EncodeToString(mac.Sum(nil))

	return hmac.Equal([]byte(strings.ToLower(provided)), []byte(expected))
}

func parseWebhookTimestamp(raw string) (time.Time, bool) {
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		return time.Time{}, false
	}
	if v >= unixMillisThreshold {
		return time.UnixMilli(v), true
	}
	return time.Unix(v, 0), true
}

func withinReplayWindow(ts, now time.Time) bool {
	delta := now.Sub(ts)
	if delta < 0 {
		delta = -delta
	}
	return delta <= maxWebhookReplayWindow
}
