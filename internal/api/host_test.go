package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gorilla/websocket"

	"personal-ai-workspace/internal/config"
	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/storage/sqlite"
)

// authRouter serves the real router with token auth, audit and the event stream.
func authRouter(t *testing.T) (http.Handler, *security.TokenStore, func() []storage.AuditLog) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	cfg := config.Config{}
	cfg.Server.BindAddress = "127.0.0.1"
	cfg.Server.AllowedOrigins = []string{"https://dev.example:8443"}
	cfg.Notifications.AppURL = "https://v-agents.tail1.ts.net"
	cfg.Events.HeartbeatIntervalSeconds = 30
	tokens := security.NewTokenStore(sqlite.NewTokenRepo(db), domain.SystemClock, 10, time.Minute)
	audit := security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, log)
	h := NewRouter(Deps{Config: cfg, Log: log, Tokens: tokens, Audit: audit, Bus: testBus(db, log),
		WebFS: fstest.MapFS{"index.html": {Data: []byte("<html></html>")}}})
	rows := func() []storage.AuditLog {
		var out []storage.AuditLog
		db.Order("id").Find(&out)
		return out
	}
	return h, tokens, rows
}

// A Host header that names no address of hostd gets 421 on every kind of route: a page
// that rebinds its own DNS name to 127.0.0.1 cannot use the browser to reach hostd.
func TestHostAllowList(t *testing.T) {
	h, tokens, _ := authRouter(t)
	_, secret, _ := tokens.Create(context.Background(), "phone")
	cases := []struct {
		host string
		want bool
	}{
		{"127.0.0.1:8090", true}, {"localhost:1234", true}, {"[::1]:8090", true}, {"localhost", true},
		{"v-agents.tail1.ts.net", true}, {"V-Agents.tail1.ts.net.", true}, {"dev.example:8443", true},
		{"rebind.evil.example", false}, {"rebind.evil.example:8090", false}, {"127.0.0.1.evil.example", false}, {"", false},
	}
	paths := []struct{ method, path string }{
		{http.MethodGet, "/health"}, {http.MethodGet, "/api/v1/auth/check"}, {http.MethodGet, "/"},
		{http.MethodPost, "/api/v1/hooks/claude/pre_tool_use"}, {http.MethodOptions, "/api/v1/tasks"},
	}
	for _, c := range cases {
		for _, p := range paths {
			req := httptest.NewRequest(p.method, p.path, nil)
			req.Host = c.host
			req.Header.Set("Authorization", "Bearer "+secret)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)
			if refused := w.Code == http.StatusMisdirectedRequest; refused == c.want {
				t.Errorf("Host %q %s %s: status %d", c.host, p.method, p.path, w.Code)
			}
		}
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/api/v1/events/stream"
	_, resp, err := websocket.DefaultDialer.Dial(wsURL, http.Header{"Host": {"rebind.evil.example"}})
	if err == nil || resp == nil || resp.StatusCode != http.StatusMisdirectedRequest {
		t.Fatalf("WebSocket upgrade with a rebind Host: err=%v resp=%v", err, resp)
	}
}

// Ten bad tokens from the shared loopback address must not lock out the phone's valid
// token (HTTP and WebSocket); bad tokens get 429 while locked; audit rows stay bounded.
func TestLockoutKeepsValidTokensWorking(t *testing.T) {
	h, tokens, rows := authRouter(t)
	_, secret, _ := tokens.Create(context.Background(), "phone")
	get := func(token string) int {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/check", nil)
		req.Host = "127.0.0.1:8090"
		req.RemoteAddr = "127.0.0.1:50000"
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w.Code
	}
	for i := 0; i < 50; i++ {
		get("pat_wrong")
	}
	if code := get("pat_wrong"); code != http.StatusTooManyRequests {
		t.Fatalf("bad token while locked: %d, want 429", code)
	}
	if code := get(secret); code != http.StatusOK {
		t.Fatalf("valid token while the address is locked: %d, want 200", code)
	}
	if n := len(rows()); n != 2 {
		t.Fatalf("%d audit rows for 51 bad tokens, want 2 (first failure + lockout)", n)
	}

	srv := httptest.NewServer(h) // peer is 127.0.0.1 too, so the same address is locked
	defer srv.Close()
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(srv.URL, "http")+"/api/v1/events/stream", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.WriteJSON(wsIn{Type: "auth", Token: secret})
	var hello wsOut
	conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	if err := conn.ReadJSON(&hello); err != nil || hello.Type != "hello" {
		t.Fatalf("WebSocket with a valid token while locked: %+v %v", hello, err)
	}
}
