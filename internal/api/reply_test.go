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

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/config"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
	"github.com/vietnguyen87/v-agents/internal/task"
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
	tasks := testTasks(db, log, task.Options{})
	now := time.Now().UTC()
	for id, st := range map[string]domain.TaskStatus{"run": domain.StatusRunning, "wait": domain.StatusWaitingForInput} {
		seed(t, db, domain.Task{ID: id, Title: id, Provider: "claude", Category: "coding", Mode: agent.ModeInteractive,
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
