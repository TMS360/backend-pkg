package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestPrivateNetworkOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.RedirectTrailingSlash = false
	internal := r.Group("/internal", PrivateNetworkOnly())
	internal.GET("/stats", func(c *gin.Context) {
		c.String(http.StatusOK, "ok")
	})

	cases := []struct {
		name       string
		host       string
		headers    map[string]string
		path       string
		wantStatus int
	}{
		{
			name:       "railway internal host passes",
			host:       "accounting.railway.internal:8080",
			path:       "/internal/stats",
			wantStatus: http.StatusOK,
		},
		{
			name:       "openship bare service host passes",
			host:       "accounting:8080",
			path:       "/internal/stats",
			wantStatus: http.StatusOK,
		},
		{
			name:       "public domain rejected with 404",
			host:       "accounting-dev.chassiq.io",
			path:       "/internal/stats",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "localhost rejected with 404",
			host:       "localhost:8080",
			path:       "/internal/stats",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "railway edge header rejected even with internal host",
			host:       "accounting.railway.internal:8080",
			headers:    map[string]string{"X-Railway-Edge": "1"},
			path:       "/internal/stats",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "forwarded host header rejected even with bare host",
			host:       "accounting:8080",
			headers:    map[string]string{"X-Forwarded-Host": "accounting-dev.chassiq.io"},
			path:       "/internal/stats",
			wantStatus: http.StatusNotFound,
		},
		{
			name:       "trailing slash returns 404 without 307 redirect",
			host:       "accounting-dev.chassiq.io",
			path:       "/internal/stats/",
			wantStatus: http.StatusNotFound,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "http://"+tc.host+tc.path, nil)
			req.Host = tc.host
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			w := httptest.NewRecorder()
			r.ServeHTTP(w, req)
			if w.Code != tc.wantStatus {
				t.Fatalf("got status %d, want %d (body=%q)", w.Code, tc.wantStatus, w.Body.String())
			}
		})
	}
}
