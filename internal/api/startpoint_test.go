package api

import (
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

	"personal-ai-workspace/internal/agent"
	"personal-ai-workspace/internal/agent/mock"
	"personal-ai-workspace/internal/approval"
	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/storage/sqlite"
	"personal-ai-workspace/internal/task"
	"personal-ai-workspace/internal/usage"
	"personal-ai-workspace/internal/workspace"
)

// TestRepositoriesAndBranchFrom covers the start-point contract: each repository reports
// the isolation a task gets by default, the response names the default start point, and
// task creation accepts a valid branch_from and refuses an unknown one with a 400.
func TestRepositoriesAndBranchFrom(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	root, _ := filepath.EvalSymlinks(t.TempDir())
	for _, name := range []string{"svc", "web"} {
		dir := filepath.Join(root, name)
		os.Mkdir(dir, 0o700)
		gitCmd(t, dir, "init", "-q")
		gitCmd(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
		gitCmd(t, dir, "branch", "feat/x")
	}
	wtRoot, _ := filepath.EvalSymlinks(t.TempDir())
	ws := workspace.NewManager(sqlite.NewRepositoryRepo(db), security.NewPathGuard([]string{root, wtRoot}), wtRoot)
	for _, name := range []string{"svc", "web"} {
		if _, err := ws.AddRepository(context.Background(), name, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	reg := agent.NewRegistry()
	reg.Register(&mock.Provider{HostdPath: os.Args[0]})
	tasks := task.NewManager(db, testBus(db, log), reg, nil, ws, approval.NewManager(db, time.Minute),
		usage.NewTracker(sqlite.NewUsageRepo(db), domain.SystemClock), security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, log), testInbox(db, log), log, task.Options{
			DefaultBaseRef: "origin/master", DefaultIsolation: "worktree", RepoIsolation: map[string]string{"web": "auto"}})

	s := &Server{d: Deps{Tasks: tasks, Workspace: ws}}
	r := gin.New()
	r.GET("/repositories", s.listRepos)
	r.POST("/tasks", s.createTask)
	call := func(method, path, body string) (int, map[string]any) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		var resp map[string]any
		json.Unmarshal(w.Body.Bytes(), &resp)
		return w.Code, resp
	}

	code, resp := call(http.MethodGet, "/repositories", "")
	if code != http.StatusOK || resp["default_base_ref"] != "origin/master" || resp["default_isolation"] != "worktree" {
		t.Fatalf("repositories: %d %v", code, resp)
	}
	got := map[string]any{}
	for _, x := range resp["repositories"].([]any) {
		repo := x.(map[string]any)
		got[repo["name"].(string)] = repo["isolation"]
		if repo["path"] == "" || repo["id"] == "" {
			t.Errorf("repository fields lost: %v", repo)
		}
	}
	if got["svc"] != "worktree" || got["web"] != "auto" {
		t.Fatalf("effective isolation: %v", got)
	}

	code, resp = call(http.MethodPost, "/tasks", `{"title":"x","repository_id":"svc","provider":"mock","branch_from":"feat/x"}`)
	if code != http.StatusCreated || resp["base_ref"] != "feat/x" || resp["isolation"] != "worktree" {
		t.Fatalf("create with branch_from: %d %v", code, resp)
	}
	code, resp = call(http.MethodPost, "/tasks", `{"title":"x","repository_id":"svc","provider":"mock","branch_from":"feat/nope"}`)
	if code != http.StatusBadRequest || !strings.Contains(resp["error"].(string), "feat/nope") {
		t.Fatalf("unknown branch_from: %d %v", code, resp)
	}
	code, _ = call(http.MethodPost, "/tasks", `{"title":"x","repository_id":"web","provider":"mock","branch_from":"feat/x"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("branch_from with the repository's auto isolation must be refused: %d", code)
	}
}
