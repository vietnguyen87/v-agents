package api

import (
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
	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/storage/sqlite"
	"personal-ai-workspace/internal/task"
	"personal-ai-workspace/internal/usage"
)

func TestTaskChecksEndpoint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tasks := task.NewManager(db, testBus(db, log), agent.NewRegistry(), nil, nil, approval.NewManager(db, time.Minute),
		usage.NewTracker(sqlite.NewUsageRepo(db), domain.SystemClock), security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, log), testInbox(db, log), log, task.Options{})
	now := time.Now().UTC()
	db.Create(&storage.Task{ID: "t1", Title: "t1", Provider: "claude", Category: "coding", Mode: agent.ModeInteractive,
		WorkingDir: filepath.Join(t.TempDir(), "gone"), SessionID: "s1", Status: storage.StatusCompleted,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
	one := 1
	db.Create(&storage.CheckRun{ID: "r1", TaskID: "t1", SessionID: "s1", Provider: "claude", Ref: "a", Kind: "build",
		CheckText: "go build ./...", Result: storage.CheckFail, ExitCode: &one, OutputTail: "undefined: foo", DurationMs: 4210,
		RecordedHead: "h", Fingerprint: "f", ObservedAt: now, CreatedAt: now})
	db.Create(&storage.CheckRun{ID: "r2", TaskID: "t1", SessionID: "s1", Provider: "claude", Ref: "b", Kind: "test",
		CheckText: "go test ./...", Result: storage.CheckUnknown, ObservedAt: now, CreatedAt: now.Add(-time.Minute)})

	s := &Server{d: Deps{Tasks: tasks}}
	r := gin.New()
	r.GET("/tasks/:id/checks", s.taskChecks)
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tasks/t1/checks", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	var resp struct {
		SessionID   string           `json:"session_id"`
		SessionLive bool             `json:"session_live"`
		Checks      []map[string]any `json:"checks"`
	}
	json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.SessionID != "s1" || resp.SessionLive || len(resp.Checks) != 2 {
		t.Fatalf("resp = %s", w.Body)
	}
	fail, unknown := resp.Checks[0], resp.Checks[1]
	want := map[string]any{"kind": "build", "check": "go build ./...", "result": "fail", "exit_code": 1.0, "duration_ms": 4210.0,
		"session_id": "s1", "stale": nil, "output_tail": "undefined: foo"}
	for k, v := range want {
		if fail[k] != v {
			t.Errorf("fail[%s] = %v, want %v", k, fail[k], v)
		}
	}
	if _, ok := fail["observed_at"]; !ok {
		t.Error("observed_at missing")
	}
	for _, k := range []string{"fingerprint", "recorded_head", "ref", "provider", "task_id", "id"} {
		if _, ok := fail[k]; ok {
			t.Errorf("internal field %s exposed", k)
		}
	}
	if _, ok := unknown["output_tail"]; ok || unknown["exit_code"] != nil || unknown["stale"] != nil {
		t.Errorf("unknown row = %v", unknown)
	}

	w = httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/tasks/nope/checks", nil))
	if w.Code != http.StatusNotFound {
		t.Fatalf("unknown task: %d", w.Code)
	}
}
