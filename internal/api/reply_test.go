package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"personal-ai-workspace/internal/agent"
	"personal-ai-workspace/internal/approval"
	"personal-ai-workspace/internal/config"
	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/storage/sqlite"
	"personal-ai-workspace/internal/task"
	"personal-ai-workspace/internal/usage"
)

// TestReplyGuards covers the answers that never reach a terminal: web input off,
// a task that is no longer waiting, and an empty reply.
func TestReplyGuards(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tasks := task.NewManager(db, testBus(db, log), nil, nil, nil, approval.NewManager(db, time.Minute),
		usage.NewTracker(sqlite.NewUsageRepo(db), domain.SystemClock), security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, log), testInbox(db, log), log, task.Options{})
	now := time.Now().UTC()
	for id, st := range map[string]storage.TaskStatus{"run": storage.StatusRunning, "wait": storage.StatusWaitingForInput} {
		db.Create(&storage.Task{ID: id, Title: id, Provider: "claude", Category: "coding", Mode: agent.ModeInteractive,
			Status: st, SessionID: "s-" + id, CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
	}

	cases := []struct {
		name, id, body string
		webInput       bool
		want           int
		wantStatus     string
	}{
		{"web input disabled", "wait", `{"text":"continue"}`, false, http.StatusForbidden, ""},
		{"task no longer waiting", "run", `{"text":"continue"}`, true, http.StatusConflict, "RUNNING"},
		{"empty reply", "wait", `{"text":"  \n "}`, true, http.StatusBadRequest, ""},
		{"unknown task", "nope", `{"text":"continue"}`, true, http.StatusNotFound, ""},
	}
	for _, c := range cases {
		s := &Server{d: Deps{Config: config.Config{Terminal: config.TerminalConfig{WebInputEnabled: c.webInput}}, Tasks: tasks}}
		r := gin.New()
		r.POST("/tasks/:id/reply", s.replyTask)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/tasks/"+c.id+"/reply", strings.NewReader(c.body)))
		var resp struct{ Status string }
		json.Unmarshal(w.Body.Bytes(), &resp)
		if w.Code != c.want || resp.Status != c.wantStatus {
			t.Errorf("%s: got %d status=%q, want %d status=%q (%s)", c.name, w.Code, resp.Status, c.want, c.wantStatus, w.Body)
		}
	}
}
