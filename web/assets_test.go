package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestUIRoutesDoNotCaptureAPIOrMissingAssets(t *testing.T) {
	handler := Handler()
	for _, tc := range []struct {
		method, path string
		status       int
		html         bool
	}{
		{"GET", "/", 200, true},
		{"GET", "/assets/entity/example", 200, true},
		{"GET", "/api/v1/not-real", 404, false},
		{"GET", "/mcp", 404, false},
		{"GET", "/healthz", 404, false},
		{"GET", "/readyz", 404, false},
		{"GET", "/assets/not-real.js", 404, false},
		{"POST", "/", http.StatusMethodNotAllowed, false},
	} {
		t.Run(tc.method+tc.path, func(t *testing.T) {
			r := httptest.NewRecorder()
			handler.ServeHTTP(r, httptest.NewRequest(tc.method, tc.path, nil))
			if r.Code != tc.status {
				t.Fatalf("status %d, expected %d", r.Code, tc.status)
			}
			if html := strings.Contains(r.Body.String(), "<html"); html != tc.html {
				t.Fatalf("HTML=%v, expected %v", html, tc.html)
			}
		})
	}
}
