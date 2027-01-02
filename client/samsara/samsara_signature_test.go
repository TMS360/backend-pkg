package samsara

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strconv"
	"testing"
	"time"
)

func signSamsaraV1(t *testing.T, secretB64, timestamp string, body []byte) string {
	t.Helper()
	key, err := base64.StdEncoding.DecodeString(secretB64)
	if err != nil {
		t.Fatalf("decode secret: %v", err)
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte("v1:" + timestamp + ":"))
	mac.Write(body)
	return "v1=" + hex.EncodeToString(mac.Sum(nil))
}

func TestVerifyWebhookDelivery_ValidAndInvalid(t *testing.T) {
	secret := base64.StdEncoding.EncodeToString([]byte("raw-samsara-webhook-secret"))
	body := []byte(`{"eventId":"abc","eventMs":1700000000000,"eventType":"EngineFaultOn"}`)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	sig := signSamsaraV1(t, secret, ts, body)

	if !VerifyWebhookDelivery(body, secret, ts, sig) {
		t.Fatal("expected valid v1 delivery signature to verify")
	}
	if VerifyWebhookDelivery([]byte(`{"tampered":true}`), secret, ts, sig) {
		t.Fatal("expected tampered body to fail")
	}
	if VerifyWebhookDelivery(body, secret, ts, sig[3:]) {
		t.Fatal("expected signature without v1= prefix to fail")
	}
	if VerifyWebhookDelivery(body, "not-valid-base64!!!", ts, sig) {
		t.Fatal("expected invalid base64 secret to fail")
	}
	if VerifyWebhookDelivery(body, "", ts, sig) {
		t.Fatal("expected empty secret to fail")
	}
	if VerifyWebhookDelivery(body, secret, "", sig) {
		t.Fatal("expected empty timestamp to fail")
	}
	if VerifyWebhookDelivery(body, secret, ts, "") {
		t.Fatal("expected empty signature to fail")
	}
}

func TestVerifyWebhookDelivery_ReplayWindow(t *testing.T) {
	secret := base64.StdEncoding.EncodeToString([]byte("raw-samsara-webhook-secret"))
	body := []byte(`{"eventId":"abc"}`)
	now := time.Unix(1_750_000_000, 0)

	cases := []struct {
		name string
		ts   string
		want bool
	}{
		{"exact now", strconv.FormatInt(now.Unix(), 10), true},
		{"past inside window", strconv.FormatInt(now.Add(-4*time.Minute-59*time.Second).Unix(), 10), true},
		{"future inside window", strconv.FormatInt(now.Add(4*time.Minute+59*time.Second).Unix(), 10), true},
		{"stale 5m01s", strconv.FormatInt(now.Add(-5*time.Minute-time.Second).Unix(), 10), false},
		{"stale 10m", strconv.FormatInt(now.Add(-10*time.Minute).Unix(), 10), false},
		{"future 5m01s", strconv.FormatInt(now.Add(5*time.Minute+time.Second).Unix(), 10), false},
		{"future 10m", strconv.FormatInt(now.Add(10*time.Minute).Unix(), 10), false},
		{"non-numeric", "abc", false},
		{"zero", "0", false},
		{"negative", "-5", false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sig := signSamsaraV1(t, secret, tc.ts, body)
			got := VerifyWebhookDeliveryAt(body, secret, tc.ts, sig, now)
			if got != tc.want {
				t.Fatalf("VerifyWebhookDeliveryAt(ts=%q) = %v, want %v", tc.ts, got, tc.want)
			}
		})
	}
}

func TestVerifyWebhookSignature_Valid(t *testing.T) {
	secret := "test-secret-key"
	body := []byte(`{"eventId":"abc","eventMs":1700000000000,"eventType":"EngineFaultOn"}`)

	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	sig := hex.EncodeToString(mac.Sum(nil))

	if !VerifyWebhookSignature(body, secret, sig) {
		t.Fatal("expected signature to verify with raw hex")
	}
	if !VerifyWebhookSignature(body, secret, "v1="+sig) {
		t.Fatal("expected signature to verify with v1= prefix")
	}
	if !VerifyWebhookSignature(body, secret, "sha256="+sig) {
		t.Fatal("expected signature to verify with sha256= prefix")
	}
}

func TestVerifyWebhookSignature_Invalid(t *testing.T) {
	secret := "test-secret-key"
	body := []byte(`{"a":1}`)

	if VerifyWebhookSignature(body, secret, "deadbeef") {
		t.Fatal("expected invalid signature to fail")
	}
	if VerifyWebhookSignature(body, "", "deadbeef") {
		t.Fatal("expected empty secret to fail")
	}
	if VerifyWebhookSignature(body, secret, "") {
		t.Fatal("expected empty signature to fail")
	}

	// Tampered body
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(`{"a":2}`))
	wrongSig := hex.EncodeToString(mac.Sum(nil))
	if VerifyWebhookSignature(body, secret, wrongSig) {
		t.Fatal("expected mismatched signature to fail")
	}
}
