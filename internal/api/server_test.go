package api

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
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
