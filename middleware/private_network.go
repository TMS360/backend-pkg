package middleware

import (
	"log/slog"
	"net"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

const (
	privateRailwaySuffix = ".railway.internal"
	headerRailwayEdge    = "X-Railway-Edge"
	headerForwardedHost  = "X-Forwarded-Host"
)

var plainNotFoundBody = []byte("404 page not found")

// IsPrivateRailwayHost reports whether rawHost (host or host:port) names a
// service on Railway's private network (*.railway.internal). It rejects empty
// hosts, bare ".railway.internal", malformed or non-numeric ports, and any
// public domain or look-alike suffix (DEV-5777).
func IsPrivateRailwayHost(rawHost string) bool {
	host, ok := hostWithoutPort(rawHost)
	if !ok {
		return false
	}
	prefix, ok := strings.CutSuffix(host, privateRailwaySuffix)
	if !ok || prefix == "" {
		return false
	}
	for _, label := range strings.Split(prefix, ".") {
		if !isDNSLabel(label) {
			return false
		}
	}
	return true
}

// IsPrivateServiceHost reports whether rawHost (host or host:port) is a bare
// service name on the container network, the way services call each other on
// OpenShip ("files:8080"). A public domain always has a dot, so it never
// matches; "localhost" is refused (DEV-5815).
func IsPrivateServiceHost(rawHost string) bool {
	host, ok := hostWithoutPort(rawHost)
	if !ok || host == "localhost" || strings.Contains(host, ".") {
		return false
	}
	return isDNSLabel(host)
}

func hostWithoutPort(rawHost string) (string, bool) {
	if rawHost == "" {
		return "", false
	}
	host := rawHost
	if strings.Contains(rawHost, ":") {
		h, port, err := net.SplitHostPort(rawHost)
		if err != nil || port == "" || !isASCIIUint(port) {
			return "", false
		}
		host = h
	}
	return strings.ToLower(host), true
}

func isDNSLabel(label string) bool {
	if label == "" || label[0] == '-' || label[len(label)-1] == '-' {
		return false
	}
	for i := 0; i < len(label); i++ {
		ch := label[i]
		if !((ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-') {
			return false
		}
	}
	return true
}

func isASCIIUint(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return len(s) > 0
}

// IsPrivateNetworkRequest reports whether r arrived over the private network
// rather than through a public edge proxy. A request is admitted only when Host
// names a *.railway.internal service (DEV-5777) or a bare container service
// name (OpenShip, DEV-5815) and carries no public-edge forwarding headers
// (X-Railway-Edge, X-Forwarded-Host).
func IsPrivateNetworkRequest(r *http.Request) bool {
	if r == nil {
		return false
	}
	if r.Header.Get(headerRailwayEdge) != "" || r.Header.Get(headerForwardedHost) != "" {
		return false
	}
	return IsPrivateRailwayHost(r.Host) || IsPrivateServiceHost(r.Host)
}

// PrivateNetworkOnly refuses any request that did not arrive over the private
// network with the same plain 404 Gin returns for an unknown path, so
// internet callers cannot tell the route exists (DEV-5777, DEV-6870). Every
// refusal is logged at warn level without logging any auth headers.
func PrivateNetworkOnly() gin.HandlerFunc {
	return func(ctx *gin.Context) {
		if !IsPrivateNetworkRequest(ctx.Request) {
			slog.WarnContext(ctx.Request.Context(), "internal route refused from non-private host",
				"method", ctx.Request.Method,
				"path", ctx.Request.URL.Path,
				"host", ctx.Request.Host,
				"client_ip", ctx.ClientIP(),
			)
			ctx.Data(http.StatusNotFound, "text/plain", plainNotFoundBody)
			ctx.Abort()
			return
		}
		ctx.Next()
	}
}
