package ratelimit

import (
	"context"
	"time"

	"github.com/TMS360/backend-pkg/cache"
	"github.com/go-redis/redis/v8"
)

// incrExpireTTLScript atomically increments a counter, sets its TTL on first
// hit, and returns {count, pttl_ms}. Returning PTTL in the same round-trip lets
// throttled responses advertise the real seconds remaining in the window instead
// of the full window length (DEV-6497).
var incrExpireTTLScript = redis.NewScript(`
local n = redis.call('INCR', KEYS[1])
local pttl
if n == 1 then
  redis.call('PEXPIRE', KEYS[1], ARGV[1])
  pttl = tonumber(ARGV[1])
else
  pttl = redis.call('PTTL', KEYS[1])
  if pttl < 0 then
    redis.call('PEXPIRE', KEYS[1], ARGV[1])
    pttl = tonumber(ARGV[1])
  end
end
return {n, pttl}
`)

// Allow reports whether a request keyed by `key` is within `limit` per `window`.
// Uses Redis INCR+PEXPIRE via Lua for atomic fixed-window counting shared across
// replicas and microservices.
//
// Fail-open: if Redis is not initialized or returns an error, Allow returns true
// so transient infra problems don't lock out legitimate traffic. Callers that
// need fail-closed semantics should check the returned error.
func Allow(ctx context.Context, key string, limit int, window time.Duration) (bool, error) {
	allowed, _, err := AllowWithRetryAfter(ctx, key, limit, window)
	return allowed, err
}

// AllowWithRetryAfter reports whether a request keyed by `key` is within `limit`
// per `window`, along with the remaining duration of the current window when
// throttled (DEV-6497). Uses Redis INCR+PEXPIRE+PTTL via Lua in a single
// round-trip so the returned retry delay matches the actual window reset.
//
// When allowed is true, retryAfter is 0. When allowed is false, retryAfter is
// the remaining TTL (falling back to window if Redis reports a non-positive
// TTL). Fail-open semantics match Allow.
func AllowWithRetryAfter(ctx context.Context, key string, limit int, window time.Duration) (bool, time.Duration, error) {
	rdb := cache.Client()
	if rdb == nil {
		return true, 0, nil
	}

	res, err := incrExpireTTLScript.Run(ctx, rdb, []string{"ratelimit:" + key}, window.Milliseconds()).Int64Slice()
	if err != nil {
		return true, 0, err
	}
	if len(res) < 2 {
		return true, 0, nil
	}
	n, pttlMs := res[0], res[1]
	if n <= int64(limit) {
		return true, 0, nil
	}
	remaining := time.Duration(pttlMs) * time.Millisecond
	if remaining <= 0 {
		remaining = window
	}
	return false, remaining, nil
}
