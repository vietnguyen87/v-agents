package api

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"personal-ai-workspace/internal/agent"
	"personal-ai-workspace/internal/approval"
	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/storage/sqlite"
	"personal-ai-workspace/internal/task"
	"personal-ai-workspace/internal/usage"
)

// TestListTasksIncludesLastReplies checks that the task list carries the agent's stored
// reply for the tasks that have one, next to the unchanged tasks array.
func TestListTasksIncludesLastReplies(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tasks := task.NewManager(db, testBus(db, log), nil, nil, nil, approval.NewManager(db, time.Minute),
		usage.NewTracker(sqlite.NewUsageRepo(db), domain.SystemClock), security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, log), testInbox(db, log), log, task.Options{})
	inbox := testInbox(db, log)
	now := time.Now().UTC()
	for id, st := range map[string]storage.TaskStatus{"run": storage.StatusRunning, "wait": storage.StatusWaitingForInput} {
		db.Create(&storage.Task{ID: id, Title: id, Provider: "claude", Category: "coding", Mode: agent.ModeInteractive,
			Status: st, CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
	}
	ev := storage.Event{Seq: 1, ID: "ev-1", Type: event.AgentWaitingInput, Source: "test", Severity: "info",
		TaskID: "wait", Message: "m", Payload: `{"last_message":"Which test should I fix first?"}`, CreatedAt: now}
	if err := inbox.Project(context.Background(), domain.Event(ev)); err != nil {
		t.Fatal(err)
	}

	s := &Server{d: Deps{Tasks: tasks, Inbox: inbox, Log: log}}
	r := gin.New()
	r.GET("/tasks", s.listTasks)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tasks?active=1", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var resp struct {
		Tasks       []storage.Task    `json:"tasks"`
		LastReplies map[string]string `json:"last_replies"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if len(resp.Tasks) != 2 {
		t.Errorf("tasks = %d, want 2", len(resp.Tasks))
	}
	if got := resp.LastReplies["wait"]; got != "Which test should I fix first?" || len(resp.LastReplies) != 1 {
		t.Errorf("last_replies = %v, want only the waiting task's reply", resp.LastReplies)
	}
}
