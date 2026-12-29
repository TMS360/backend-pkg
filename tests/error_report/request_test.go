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

	"github.com/TMS360/backend-pkg/middleware"
	"github.com/TMS360/backend-pkg/observability"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

// TestErrorReportRequest sends real requests through the real middleware and
// the real client, and reads what arrives at the receiver. It has its own package
// because the client is global.
func TestErrorReportRequest(t *testing.T) {
	var mu sync.Mutex
	var got strings.Builder
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		got.Write(b)
		mu.Unlock()
	}))
	defer receiver.Close()
	require.True(t, observability.Init(observability.Config{
		DSN: strings.Replace(receiver.URL, "http://", "http://key@", 1) + "/1", Env: "test", Service: "report-test",
	}))

	// Made at run time: a report quotes the source lines around each frame.
	body, header := uuid.NewString(), uuid.NewString()

	left := []string{"Authorization", "Cookie", "X-Guest-Token", "X-Added-Later", middleware.HeaderInternalToken, middleware.HeaderRouterSecret}

	gin.SetMode(gin.TestMode)
	router := gin.New()
	router.Use(gin.CustomRecoveryWithWriter(io.Discard, func(c *gin.Context, _ any) { c.AbortWithStatus(http.StatusInternalServerError) }))
	router.Use(observability.GinMiddleware(), middleware.RequestID())
	read := func(c *gin.Context) {
		b, _ := io.ReadAll(c.Request.Body)
		require.Contains(t, string(b), body, "the handler still gets the body")
		require.Equal(t, header, c.GetHeader(middleware.HeaderInternalToken), "and the header")
	}
	router.POST("/error", func(c *gin.Context) {
		read(c)
		observability.CaptureWithCtx(c.Request.Context(), errors.New("report me"))
	})
	router.POST("/panic", func(c *gin.Context) {
		read(c)
		panic("report me")
	})

	for _, path := range []string{"/error", "/panic"} {
		t.Run(path, func(t *testing.T) {
			mu.Lock()
			got.Reset()
			mu.Unlock()
			req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"note":"`+body+`"}`))
			for _, h := range left {
				req.Header.Set(h, header)
			}
			req.Header["x-added-later"] = []string{header}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", "user-agent-marker")
			req.Header.Set("X-Request-ID", "request-id-marker")
			router.ServeHTTP(httptest.NewRecorder(), req)

			var out string
			require.Eventually(t, func() bool {
				mu.Lock()
				defer mu.Unlock()
				out = got.String()
				return strings.Contains(out, `"type":"event"`)
			}, 10*time.Second, 10*time.Millisecond, "no report arrived")
			require.NotContains(t, out, body)
			require.NotContains(t, out, header)
			for _, h := range left {
				require.NotContains(t, strings.ToLower(out), `"`+strings.ToLower(h)+`":`)
			}
			require.Contains(t, out, `"Content-Type":"application/json"`)
			require.Contains(t, out, "user-agent-marker")
			require.Contains(t, out, "report me")
			require.Contains(t, out, `"method":"POST"`)
			require.Contains(t, out, "example.com"+path)
			require.Contains(t, out, "request-id-marker")
			require.Contains(t, out, `"stacktrace"`)
			require.Contains(t, out, "request_test.go")
		})
	}
}
