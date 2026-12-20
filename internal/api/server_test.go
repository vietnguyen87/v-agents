package api

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"github.com/vietnguyen87/v-agents/apps/mobile"
	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/notification"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/session"
	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
	"github.com/vietnguyen87/v-agents/internal/task"
	"github.com/vietnguyen87/v-agents/internal/usage"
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

// testBus wires an event bus on db the way app does, without projectors.
func testBus(db *gorm.DB, log *slog.Logger) *event.Bus {
	return event.NewBus(sqlite.NewEventStore(db), sqlite.NewTxRunner(db), domain.SystemClock, log)
}

// testApprovals wires an approval Manager on db the way app does, with a one-minute timeout.
func testApprovals(db *gorm.DB) *approval.Manager {
	return approval.NewManager(sqlite.NewApprovalRepo(db), domain.SystemClock, time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

// testInbox wires an Inbox on db the way app does.
func testInbox(db *gorm.DB, log *slog.Logger) *notification.Inbox {
	return notification.NewInbox(sqlite.NewNotificationRepo(db), domain.SystemClock, log)
}

// testSubs wires the push subscription rules on db the way app does.
func testSubs(db *gorm.DB) *notification.Subscriptions {
	return notification.NewSubscriptions(sqlite.NewPushSubscriptionRepo(db), sqlite.NewTxRunner(db), domain.SystemClock)
}

// testTasks wires a task manager on db the way app does. Its tmux binary does not exist,
// so no session is ever live; edit replaces the collaborators a test needs.
func testTasks(db *gorm.DB, log *slog.Logger, opt task.Options, edit ...func(*task.Deps)) *task.Manager {
	d := task.Deps{
		Tasks: sqlite.NewTaskRepo(db), Sessions: sqlite.NewAgentSessionRepo(db), Checks: sqlite.NewCheckRunRepo(db),
		Tx: sqlite.NewTxRunner(db), Now: domain.SystemClock,
		Runner:    &session.Tmux{Path: filepath.Join(os.TempDir(), "pa-api-test-no-tmux"), Socket: "pa-api-test"},
		Providers: agent.NewRegistry(), Approvals: testApprovals(db), Events: testBus(db, log),
		Audit: security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, log),
		Usage: usage.NewTracker(sqlite.NewUsageRepo(db), sqlite.NewLimitRepo(db), domain.SystemClock), Inbox: testInbox(db, log), Log: log,
	}
	for _, f := range edit {
		f(&d)
	}
	return task.NewManager(d, opt)
}
