package relaypayments

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"testing"
	"time"
)

func signRelay(t *testing.T, apiKey, timestamp string, body []byte) string {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(apiKey))
	mac.Write([]byte(timestamp))
	mac.Write(body)
	return timestamp + "|" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifyWebhookSignature_Valid(t *testing.T) {
	apiKey := "test-api-key"
	body := []byte(`{"id":"whe_abc","type":"transaction","action":"created","entity":{}}`)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	header := signRelay(t, apiKey, ts, body)

	if !VerifyWebhookSignature(body, apiKey, header) {
		t.Fatal("expected signature with fresh Unix seconds timestamp to verify")
	}

	tsMs := strconv.FormatInt(time.Now().UnixMilli(), 10)
	headerMs := signRelay(t, apiKey, tsMs, body)
	if !VerifyWebhookSignature(body, apiKey, headerMs) {
		t.Fatal("expected signature with fresh Unix milliseconds timestamp to verify")
	}
}

func TestVerifyWebhookSignature_ReplayWindow(t *testing.T) {
	apiKey := "test-api-key"
	body := []byte(`{"id":"whe_abc"}`)
	now := time.Unix(1_750_000_000, 0)

	cases := []struct {
		name string
		ts   string
		want bool
	}{
		{"exact now seconds", strconv.FormatInt(now.Unix(), 10), true},
		{"exact now millis", strconv.FormatInt(now.UnixMilli(), 10), true},
		{"past inside window", strconv.FormatInt(now.Add(-4*time.Minute-59*time.Second).Unix(), 10), true},
		{"future inside window", strconv.FormatInt(now.Add(4*time.Minute+59*time.Second).Unix(), 10), true},
		{"stale 5m01s", strconv.FormatInt(now.Add(-5*time.Minute-time.Second).Unix(), 10), false},
		{"stale 10m", strconv.FormatInt(now.Add(-10*time.Minute).Unix(), 10), false},
		{"stale 10m millis", strconv.FormatInt(now.Add(-10*time.Minute).UnixMilli(), 10), false},
		{"future 5m01s", strconv.FormatInt(now.Add(5*time.Minute+time.Second).Unix(), 10), false},
		{"future 10m", strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10), false},
		{"non-numeric", "not-a-ts", false},
		{"zero", "0", false},
		{"negative", "-100", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hdr := signRelay(t, apiKey, tc.ts, body)
			got := VerifyWebhookSignatureAt(body, apiKey, hdr, now)
			if got != tc.want {
				t.Fatalf("VerifyWebhookSignatureAt(ts=%q) = %v, want %v", tc.ts, got, tc.want)
			}
		})
	}
}

func TestVerifyWebhookSignature_TamperedBody(t *testing.T) {
	apiKey := "test-api-key"
	body := []byte(`{"id":"whe_abc"}`)
	header := signRelay(t, apiKey, strconv.FormatInt(time.Now().Unix(), 10), body)

	tampered := []byte(`{"id":"whe_xyz"}`)
	if VerifyWebhookSignature(tampered, apiKey, header) {
		t.Fatal("expected tampered body to fail verification")
	}
}

func TestVerifyWebhookSignature_WrongKey(t *testing.T) {
	body := []byte(`{}`)
	header := signRelay(t, "key-a", strconv.FormatInt(time.Now().Unix(), 10), body)

	if VerifyWebhookSignature(body, "key-b", header) {
		t.Fatal("expected wrong key to fail verification")
	}
}

func TestVerifyWebhookSignature_TimestampNotInHMAC(t *testing.T) {
	apiKey := "test-api-key"
	body := []byte(`{}`)

	// Build a header where the HMAC was computed over body only (no timestamp).
	mac := hmac.New(sha256.New, []byte(apiKey))
	mac.Write(body)
	header := strconv.FormatInt(time.Now().Unix(), 10) + "|" + hex.EncodeToString(mac.Sum(nil))

	if VerifyWebhookSignature(body, apiKey, header) {
		t.Fatal("signature without timestamp prefix in HMAC must not verify")
	}
}

func TestVerifyWebhookSignature_MalformedHeader(t *testing.T) {
	apiKey := "test-api-key"
	body := []byte(`{}`)
	cases := map[string]string{
		"no pipe":         "abcdef",
		"empty timestamp": "|abcdef",
		"empty hmac":      "1|",
		"empty header":    "",
	}
	for name, hdr := range cases {
		t.Run(name, func(t *testing.T) {
			if VerifyWebhookSignature(body, apiKey, hdr) {
				t.Fatalf("expected malformed header %q to fail", hdr)
			}
		})
	}
}

func TestVerifyWebhookSignature_EmptyKey(t *testing.T) {
	body := []byte(`{}`)
	header := signRelay(t, "k", strconv.FormatInt(time.Now().Unix(), 10), body)
	if VerifyWebhookSignature(body, "", header) {
		t.Fatal("expected empty apiKey to fail verification")
	}
}
