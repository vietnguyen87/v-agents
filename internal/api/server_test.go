package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/gin-gonic/gin"

	"personal-ai-workspace/apps/mobile"
)

func TestLoopbackOnlyRejectsRemoteAndProxiedRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	s := &Server{}
	r := gin.New()
	r.POST("/hook", s.loopbackOnly, func(c *gin.Context) { c.Status(http.StatusOK) })

	cases := []struct {
		name, remote, header string
		want                 int
	}{
		{"local hook client", "127.0.0.1:50000", "", http.StatusOK},
		{"tailnet device", "100.92.14.68:50000", "", http.StatusForbidden},
		{"relayed by tailscale serve", "127.0.0.1:50000", "X-Forwarded-For", http.StatusForbidden},
		{"relayed with identity header only", "127.0.0.1:50000", "Tailscale-User-Login", http.StatusForbidden},
	}
	for _, c := range cases {
		req := httptest.NewRequest(http.MethodPost, "/hook", nil)
		req.RemoteAddr = c.remote
		if c.header != "" {
			req.Header.Set(c.header, "x")
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		if w.Code != c.want {
			t.Errorf("%s: got %d, want %d", c.name, w.Code, c.want)
		}
	}
}

// TestWebFilesAreRevalidated: the embedded web client must not be served from a stale
// browser cache after hostd is rebuilt (iOS Home Screen apps kept old app.js).
func TestWebFilesAreRevalidated(t *testing.T) {
	web := fstest.MapFS{"app.js": {Data: []byte("x")}, "index.html": {Data: []byte("<html></html>")}}
	h := NewRouter(Deps{WebFS: web})
	for _, p := range []string{"/app.js", "/"} {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, p, nil)
		req.Host = "127.0.0.1:8080"
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-cache" {
			t.Errorf("GET %s: %d, Cache-Control %q", p, w.Code, w.Header().Get("Cache-Control"))
		}
	}
}

// TestServiceWorkerIsServedFromTheRoot checks the embedded worker: it must live at /sw.js
// (scope /), be JavaScript and be revalidated so a rebuilt hostd replaces it.
func TestServiceWorkerIsServedFromTheRoot(t *testing.T) {
	h := NewRouter(Deps{WebFS: mobile.FS()})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/sw.js", nil)
	req.Host = "127.0.0.1:8080"
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("Content-Type"), "javascript") ||
		w.Header().Get("Cache-Control") != "no-cache" || !strings.Contains(w.Body.String(), "showNotification") {
		t.Fatalf("GET /sw.js: %d %q %q", w.Code, w.Header().Get("Content-Type"), w.Header().Get("Cache-Control"))
	}
}
