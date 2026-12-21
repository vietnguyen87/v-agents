package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/checkexec"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/gitexec"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
	"github.com/vietnguyen87/v-agents/internal/task"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

// POST /tasks/{id}/verify runs the configured command with the real runner; a request cannot
// choose the command, and the result shows in GET /checks with its source.
func TestVerifyEndpoint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	gitCmd(t, repo, "init", "-q")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hi\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo, "add", ".")
	gitCmd(t, repo, "commit", "-qm", "base")
	other, _ := filepath.EvalSymlinks(t.TempDir())
	gitCmd(t, other, "init", "-q")
	ws := workspace.NewManager(sqlite.NewRepositoryRepo(db), security.NewPathGuard([]string{repo, other}), gitexec.New(), t.TempDir())
	myApp, err := ws.AddRepository(t.Context(), "my-app", repo)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := ws.AddRepository(t.Context(), "plain", other)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "ran")
	tasks := testTasks(db, log, task.Options{TasksDir: t.TempDir(), RepoVerify: map[string]task.VerifySettings{
		"my-app": {Command: "sleep 1; test -f README.md && touch " + marker, Timeout: time.Minute}}},
		func(d *task.Deps) { d.Workspace, d.CheckRunner = ws, checkexec.New() })
	s := &Server{d: Deps{Tasks: tasks}}
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set(ctxClient, "my-phone#12345678") })
	r.POST("/api/v1/tasks/:id/verify", s.verifyTask)
	r.GET("/api/v1/tasks/:id/checks", s.taskChecks)
	now := time.Now().UTC()
	for id, x := range map[string]struct {
		repo   domain.Repository
		status domain.TaskStatus
	}{"done": {myApp, domain.StatusCompleted}, "busy": {myApp, domain.StatusRunning}, "noverify": {plain, domain.StatusCompleted}} {
		seed(t, db, domain.Task{ID: id, Title: id, Provider: "claude", Category: "coding", Mode: agent.ModeInteractive, RepositoryID: x.repo.ID,
			RepoPath: x.repo.Path, WorkingDir: x.repo.Path, SessionID: "s-" + id, Status: x.status, CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
	}
	seed(t, db, domain.CheckRun{ID: "agent-run", TaskID: "done", SessionID: "s-done", Provider: "claude", Ref: "tool-1", Kind: "test",
		CheckText: "sleep 1; test -f README.md && touch " + marker, Result: domain.CheckPass, ExitCode: goldenPtr(0), ObservedAt: now, CreatedAt: now.Add(-time.Hour)})

	post := func(id, body string) (int, map[string]any) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/v1/tasks/"+id+"/verify", bytes.NewBufferString(body)))
		var out map[string]any
		json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}
	for _, body := range []string{`{"command":"rm -rf ~"}`, `{"timeout_seconds":5}`, `["x"]`} {
		if code, out := post("done", body); code != http.StatusBadRequest {
			t.Fatalf("body %s: %d %v", body, code, out)
		} else if strings.Contains(body, "command") && !strings.Contains(out["error"].(string), "cannot choose it") {
			t.Fatalf("command refusal unclear: %v", out)
		}
	}
	for id, want := range map[string]string{"busy": "no agent turn is running", "noverify": "repository plain has no verify command"} {
		if code, out := post(id, ""); code != http.StatusConflict || !strings.Contains(out["error"].(string), want) {
			t.Fatalf("%s: %d %v", id, code, out)
		}
	}
	if code, _ := post("nope", ""); code != http.StatusNotFound {
		t.Fatalf("unknown task: %d", code)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a refused request ran the command")
	}

	code, run := post("done", "{}")
	if code != http.StatusAccepted || run["source"] != "hostd" || run["task_id"] != "done" || run["timeout_seconds"] != 60.0 || run["id"] == "" {
		t.Fatalf("start: %d %v", code, run)
	}
	if code, out := post("done", ""); code != http.StatusConflict || !strings.Contains(out["error"].(string), "a verify run is in progress") {
		t.Fatalf("second request: %d %v", code, out)
	}

	type checkList struct {
		Checks []map[string]any `json:"checks"`
		Verify *struct {
			Check   string `json:"check"`
			Running bool   `json:"running"`
		} `json:"verify"`
	}
	var l checkList
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/done/checks", nil))
		l = checkList{}
		if err := json.Unmarshal(w.Body.Bytes(), &l); err != nil {
			t.Fatal(err)
		}
		if len(l.Checks) == 2 && l.Verify != nil && !l.Verify.Running {
			break
		}
	}
	if len(l.Checks) != 2 || l.Verify == nil || l.Verify.Running || l.Verify.Check != "sleep 1; test -f README.md && touch "+marker {
		t.Fatalf("checks after the run: %+v %+v", l.Checks, l.Verify)
	}
	hostd, agentRun := l.Checks[0], l.Checks[1]
	if hostd["source"] != "hostd" || hostd["result"] != "pass" || hostd["exit_code"] != 0.0 || hostd["stale"] != false || hostd["session_id"] != "" ||
		hostd["duration_ms"].(float64) < 900 {
		t.Fatalf("hostd run %v", hostd)
	}
	if agentRun["source"] != "agent" || agentRun["check"] != hostd["check"] {
		t.Fatalf("agent run of the same command %v", agentRun)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("the command did not run in the task's work tree")
	}
	audits, err := sqlite.NewAuditRepo(db).Recent(context.Background(), 20)
	if err != nil {
		t.Fatal(err)
	}
	var verifyAudits []domain.AuditLog
	for _, a := range audits {
		if a.Action == "task.verify" {
			verifyAudits = append(verifyAudits, a)
		}
	}
	if len(verifyAudits) != 1 || verifyAudits[0].Actor != "my-phone#12345678" || verifyAudits[0].Target != "done" ||
		!strings.Contains(verifyAudits[0].Detail, "run="+run["id"].(string)) {
		t.Fatalf("audit %+v", verifyAudits)
	}

	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/noverify/checks", nil))
	if !strings.Contains(w.Body.String(), `"verify":null`) {
		t.Fatalf("a task without a verify command: %s", w.Body)
	}
}
