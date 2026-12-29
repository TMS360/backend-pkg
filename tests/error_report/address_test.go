package error_report

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TMS360/backend-pkg/observability"
	"github.com/getsentry/sentry-go"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// startReporting points the real client at a local receiver. sent returns what has
// arrived since the last reset.
func startReporting(t *testing.T) (sent func() string, reset func()) {
	t.Helper()
	var mu sync.Mutex
	var got strings.Builder
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		defer mu.Unlock()
		got.Write(b)
	}))
	t.Cleanup(receiver.Close)
	require.True(t, observability.Init(observability.Config{
		DSN: strings.Replace(receiver.URL, "http://", "http://key@", 1) + "/1", Env: "test", Service: "report-test",
	}))
	sent = func() string {
		mu.Lock()
		defer mu.Unlock()
		return got.String()
	}
	reset = func() {
		mu.Lock()
		defer mu.Unlock()
		got.Reset()
	}
	return sent, reset
}

// TestErrorReportAddress sends real requests and reads the address in the error
// report and in the performance record that arrive at the receiver.
func TestErrorReportAddress(t *testing.T) {
	sent, reset := startReporting(t)
	// Performance records are off in Init; turn them on with the options it set.
	options := sentry.CurrentHub().Client().Options()
	options.EnableTracing, options.TracesSampleRate = true, 1
	require.NoError(t, sentry.Init(options))

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, _ any) { c.AbortWithStatus(http.StatusInternalServerError) }))
	router.Use(observability.GinMiddleware())
	fail := func(c *gin.Context) {
		observability.CaptureWithCtx(c.Request.Context(), errors.New("report me"))
	}
	for _, path := range []string{"/verify-email", "/api/device-tokens", "/oauth/callback", "/voice"} {
		router.GET(path, fail)
	}
	router.GET("/ws", func(*gin.Context) { panic("report me") })
	router.GET("/v1/carrier-packet/links/*token", fail)

	hidden := uuid.NewString() // made at run time: a report quotes source lines
	for _, tc := range []struct{ address, reported string }{
		{"/verify-email?token=" + hidden, `"query_string":"token=REDACTED"`},
		{"/api/device-tokens?platform=ios&token=" + hidden, "platform=ios"},
		{"/ws?Token=" + hidden + "&monkey=kept", "monkey=kept"},
		{"/oauth/callback?state=" + hidden + "&code=" + hidden + "&page=2", "page=2"},
		{"/voice?ref=kept&exp=12&sig=" + hidden, "ref=kept"},
		{"/voice?key=" + hidden + "&ref=kept", "ref=kept"},
		{"/voice?%74oken=" + hidden + "&ref=kept", "ref=kept"},
		{"/voice?ref=kept&amp;token=" + hidden, "ref=kept"},
		{"/voice?ref=kept&amp%3Btoken=" + hidden, "ref=kept"},
		{"/voice?ref=kept;+Token+=" + hidden, "ref=kept"},
		{"/voice?%zz=" + hidden + "&ref=kept", "ref=kept"},
		{"/v1/carrier-packet/links/" + hidden + "?page=2", "/v1/carrier-packet/links/REDACTED"},
		{"/v1/carrier-packet/links/a/" + hidden, "/v1/carrier-packet/links/REDACTED"},
	} {
		t.Run(strings.ReplaceAll(tc.address, hidden, "x"), func(t *testing.T) {
			reset()
			router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, tc.address, nil))

			var out string
			require.Eventually(t, func() bool {
				out = sent()
				return strings.Contains(out, `"type":"transaction"`) && strings.Contains(out, `"type":"event"`)
			}, 10*time.Second, 10*time.Millisecond, "no report arrived")
			require.NotContains(t, out, hidden)
			require.Contains(t, out, "REDACTED")
			require.Contains(t, strings.ReplaceAll(out, `\u0026`, "&"), tc.reported)
		})
	}
}
