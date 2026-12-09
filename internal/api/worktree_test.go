package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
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
	"personal-ai-workspace/internal/workspace"
)

func gitCmd(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@localhost"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// TestWorktreeEndpoints covers the archive contract: an empty body still archives, a
// stale confirmation is a 409 carrying the current preview, and the preview endpoint.
func TestWorktreeEndpoints(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	gitCmd(t, repo, "init", "-q")
	gitCmd(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	excl := filepath.Join(t.TempDir(), "exclude")
	os.WriteFile(excl, []byte("plans/\n"), 0o600)
	gitCmd(t, repo, "config", "core.excludesFile", excl)
	wtRoot, _ := filepath.EvalSymlinks(t.TempDir())
	ws := workspace.NewManager(sqlite.NewRepositoryRepo(db), security.NewPathGuard([]string{repo, wtRoot}), wtRoot)
	tasks := task.NewManager(db, testBus(db, log), agent.NewRegistry(), nil, ws, approval.NewManager(db, time.Minute),
		usage.NewTracker(sqlite.NewUsageRepo(db), domain.SystemClock), security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, log), testInbox(db, log), log, task.Options{})
	now := time.Now().UTC()
	add := func(id string, worktree bool) string {
		tk := storage.Task{ID: id, Title: id, Provider: "claude", Category: "coding", Mode: agent.ModeInteractive,
			RepoPath: repo, WorkingDir: repo, Status: storage.StatusCompleted, CreatedAt: now, UpdatedAt: now, LastActivityAt: now}
		if worktree {
			wt, branch, err := ws.CreateWorktree(repo, id, "")
			if err != nil {
				t.Fatal(err)
			}
			tk.WorktreePath, tk.Branch, tk.WorkingDir, tk.BaseCommit = wt, branch, wt, gitCmd(t, repo, "rev-parse", "HEAD")
		}
		db.Create(&tk)
		return tk.WorktreePath
	}
	add("plain", false)
	wt := add("wt-api-0001", true)
	os.MkdirAll(filepath.Join(wt, "plans"), 0o700)
	os.WriteFile(filepath.Join(wt, "plans", "r.md"), []byte("r\n"), 0o600)

	s := &Server{d: Deps{Tasks: tasks}}
	r := gin.New()
	r.POST("/tasks/:id/archive", s.archiveTask)
	r.GET("/tasks/:id/worktree", s.taskWorktree)
	r.POST("/tasks/:id/worktree/remove", s.removeTaskWorktree)
	call := func(method, path, body string) (int, map[string]any) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		var resp map[string]any
		json.Unmarshal(w.Body.Bytes(), &resp)
		return w.Code, resp
	}

	if code, resp := call(http.MethodPost, "/tasks/plain/archive", ""); code != http.StatusOK || resp["archived"] != true || resp["worktree"] != nil {
		t.Fatalf("empty-body archive: %d %v", code, resp)
	}
	if code, _ := call(http.MethodPost, "/tasks/plain/archive", "{not json"); code != http.StatusBadRequest {
		t.Fatalf("malformed body: %d", code)
	}
	code, preview := call(http.MethodGet, "/tasks/wt-api-0001/worktree", "")
	if code != http.StatusOK || preview["loss_hash"] == "" || len(preview["losses"].([]any)) != 1 {
		t.Fatalf("preview: %d %v", code, preview)
	}
	code, resp := call(http.MethodPost, "/tasks/wt-api-0001/archive", `{"remove_worktree":true,"loss_hash":"stale"}`)
	if code != http.StatusConflict || resp["preview"] == nil || resp["preview"].(map[string]any)["loss_hash"] != preview["loss_hash"] {
		t.Fatalf("stale confirmation: %d %v", code, resp)
	}
	code, resp = call(http.MethodPost, "/tasks/wt-api-0001/archive", `{"remove_worktree":true,"loss_hash":"`+preview["loss_hash"].(string)+`"}`)
	if wtRes, _ := resp["worktree"].(map[string]any); code != http.StatusOK || resp["archived"] != true || wtRes["removed"] != true {
		t.Fatalf("confirmed archive: %d %v", code, resp)
	}
	if code, _ := call(http.MethodPost, "/tasks/wt-api-0001/worktree/remove", "{}"); code != http.StatusConflict {
		t.Fatalf("removing a removed worktree: %d", code)
	}
}
