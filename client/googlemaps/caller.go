package googlemaps

import (
	"context"
	"log/slog"
	"time"
)

// Google Maps Platform bills per request, so every outbound call is money.
// logCall emits one line per call — "google_call" — carrying the operation and
// the outcome, so a sample can be ranked with `grep | sort | uniq -c` to see what
// the fallback actually costs once HERE starts failing.
//
// This is the leaner sibling of here.logCall: HERE is the primary provider and
// carries a caller-chain stack walk (DEV-653) to attribute its quota burn across
// many call paths. Google is fallback-only and reached from a handful of sites,
// so the op alone identifies the path and the stack walk would be noise.

// logCall records one outbound Google transaction. It never receives the request
// URL: the Geocoding and Places endpoints take the credential as a `key` query
// parameter, so the URL is a secret and must not reach the logs. op is passed in
// by the caller instead.
//
// answer is Google's own status from a 2xx body (empty for every other call).
// Its message is logged only after redactKey, so it can never carry the key.
func logCall(ctx context.Context, op string, status int, started time.Time, err error, answer bodyAnswer) {
	slog.LogAttrs(ctx, slog.LevelInfo, "google_call",
		slog.String("op", op),
		slog.String("outcome", outcomeOf(ctx, status, answer.Status, err)),
		slog.Int("status", status),
		slog.String("google_status", answer.Status),
		slog.String("google_message", answer.ErrorMessage),
		slog.Int64("dur_ms", time.Since(started).Milliseconds()),
	)
}

// outcomeOf splits calls into paid-and-useful vs paid-and-wasted, and separates
// retryable failures from permanent ones, so a fallback that is quietly failing
// every time is distinguishable from one that is quietly succeeding.
//
// The body status comes first on purpose (DEV-4780): Google reports a refused
// key on the Geocoding and Places endpoints as HTTP 200 with REQUEST_DENIED in
// the body, so the HTTP status alone would file it under "ok".
func outcomeOf(ctx context.Context, status int, googleStatus string, err error) string {
	switch {
	case isDenial(googleStatus):
		return "denied"
	case !isAnswer(googleStatus):
		return "google_error"
	case err == nil:
		return "ok"
	case ctx != nil && ctx.Err() != nil:
		return "ctx_canceled"
	case IsAuthError(err):
		return "auth"
	case status >= 500:
		return "http_5xx"
	case status >= 400:
		return "http_4xx"
	case status > 0:
		return "http_other"
	default:
		return "transport"
	}
}
