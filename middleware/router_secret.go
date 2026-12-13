package middleware

import (
	"crypto/subtle"
	"log/slog"
	"net/http"
	"os"
	"sync/atomic"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	// HeaderRouterSecret is the header the gateway (apollo-router) adds to every
	// request it sends to a subgraph.
	HeaderRouterSecret = "X-Router-Secret"
	// EnvRouterSecret holds the shared value. The gateway and every service that
	// mounts RequireRouterSecret read the same variable.
	EnvRouterSecret = "ROUTER_SUBGRAPH_SECRET"
)

// RequireRouterSecret lets a request through only when it carries the
// gateway header. Mount it on the GraphQL routes only (/query, /playground):
// REST routes, uploads, webhooks, sockets, health checks and gRPC keep their
// own checks and must not need the header.
//
// The value is read once, at startup, and compared exactly (not trimmed), the
// same way the gateway sends it.
//   - Unset: observe mode. Every request goes through; a request without the
//     header is logged (at most once a minute), so the callers that would be
//     refused can be found before the value is set.
//   - Set: a request whose header does not match gets 403 with one fixed body.
//
// On every path the header is removed from the request after it is read, so
// no later handler, log line or error report sees it. The value itself is
// never logged.
func RequireRouterSecret() gin.HandlerFunc {
	var lastLog atomic.Int64
	secret := os.Getenv(EnvRouterSecret)
	if secret == "" {
		slog.Warn(EnvRouterSecret + " is unset: gateway header check in observe mode")
		return func(c *gin.Context) {
			missing := c.GetHeader(HeaderRouterSecret) == ""
			c.Request.Header.Del(HeaderRouterSecret)
			if missing {
				logGatewayHeader(c, &lastLog, "request without gateway header (observe mode, let through)")
			}
			c.Next()
		}
	}
	want := []byte(secret)
	return func(c *gin.Context) {
		got := []byte(c.GetHeader(HeaderRouterSecret))
		c.Request.Header.Del(HeaderRouterSecret)
		if subtle.ConstantTimeCompare(got, want) != 1 {
			logGatewayHeader(c, &lastLog, "request without a valid gateway header refused")
			c.AbortWithStatusJSON(http.StatusForbidden, gin.H{
				"errors": []gin.H{{"message": "forbidden"}},
			})
			return
		}
		c.Next()
	}
}

// logGatewayHeader logs at most one line a minute per mounted handler.
func logGatewayHeader(c *gin.Context, last *atomic.Int64, msg string) {
	now := time.Now().Unix()
	prev := last.Load()
	if now-prev < 60 || !last.CompareAndSwap(prev, now) {
		return
	}
	slog.Warn(msg,
		"method", c.Request.Method,
		"path", c.Request.URL.Path,
		"client_ip", c.ClientIP(),
		"user_agent", c.Request.UserAgent(),
	)
}
