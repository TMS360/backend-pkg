package tests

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
// the real client, and reads what arrives at the receiver.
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
			req.Header.Set(middleware.HeaderInternalToken, header)
			req.Header[strings.ToLower(middleware.HeaderInternalToken)] = []string{header}
			req.Header.Set(middleware.HeaderRouterSecret, header)
			req.Header.Set("X-Request-ID", "request-id-marker")
			router.ServeHTTP(httptest.NewRecorder(), req)
			observability.Flush(5 * time.Second)

			mu.Lock()
			out := got.String()
			mu.Unlock()
			require.Contains(t, out, `"type":"event"`)
			require.NotContains(t, out, body)
			require.NotContains(t, out, header)
			require.Contains(t, out, "report me")
			require.Contains(t, out, `"method":"POST"`)
			require.Contains(t, out, "example.com"+path)
			require.Contains(t, out, "request-id-marker")
			require.Contains(t, out, `"stacktrace"`)
			require.Contains(t, out, "error_report_request_test.go")
		})
	}
}
