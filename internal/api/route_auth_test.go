package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

// Every API route needs a client token, except the two WebSockets (they authenticate in
// their first frame) and the provider hooks (loopback and a per-task hook token). A route
// added to the wrong group fails here.
func TestEveryAPIRouteRequiresAToken(t *testing.T) {
	srv := newGoldenServer(t)
	routes := srv.h.(*gin.Engine).Routes()
	checked := 0
	for _, rt := range routes {
		p := rt.Path
		if !strings.HasPrefix(p, "/api/v1/") || strings.HasPrefix(p, "/api/v1/hooks/") ||
			p == "/api/v1/events/stream" || p == "/api/v1/sessions/:id/stream" {
			continue
		}
		url := strings.NewReplacer(":id", "x").Replace(p)
		req := httptest.NewRequest(rt.Method, url, strings.NewReader("{}"))
		req.Host = "127.0.0.1:8080"
		w := httptest.NewRecorder()
		srv.h.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without a token: %d, want 401", rt.Method, p, w.Code)
		}
		checked++
	}
	if checked < 40 {
		t.Fatalf("only %d routes checked; did the route table move?", checked)
	}
}
