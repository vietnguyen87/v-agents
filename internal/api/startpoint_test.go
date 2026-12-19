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

	"github.com/gin-gonic/gin"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/agent/mock"
	"github.com/vietnguyen87/v-agents/internal/gitexec"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
	"github.com/vietnguyen87/v-agents/internal/task"
	"github.com/vietnguyen87/v-agents/internal/workspace"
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
	ws := workspace.NewManager(sqlite.NewRepositoryRepo(db), security.NewPathGuard([]string{root, wtRoot}), gitexec.New(), wtRoot)
	for _, name := range []string{"svc", "web"} {
		if _, err := ws.AddRepository(context.Background(), name, filepath.Join(root, name)); err != nil {
			t.Fatal(err)
		}
	}
	reg := agent.NewRegistry()
	reg.Register(&mock.Provider{HostdPath: os.Args[0]})
	tasks := testTasks(db, log, task.Options{
		DefaultBaseRef: "origin/master", DefaultIsolation: "worktree", RepoIsolation: map[string]string{"web": "auto"}},
		func(d *task.Deps) { d.Providers, d.Workspace = reg, ws })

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

// TestRepositoriesReportTheirStartPoint: each repository reports, as base_ref, where its new
// worktrees start when the task names no start point: its own base_ref, else the default.
// A task's base_ref stays what the task asked for.
func TestRepositoriesReportTheirStartPoint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	root, _ := filepath.EvalSymlinks(t.TempDir())
	wtRoot, _ := filepath.EvalSymlinks(t.TempDir())
	ws := workspace.NewManager(sqlite.NewRepositoryRepo(db), security.NewPathGuard([]string{root, wtRoot}), gitexec.New(), wtRoot)
	for _, name := range []string{"svc", "web"} {
		dir := filepath.Join(root, name)
		os.Mkdir(dir, 0o700)
		gitCmd(t, dir, "init", "-q")
		gitCmd(t, dir, "commit", "-q", "--allow-empty", "-m", "base")
		if _, err := ws.AddRepository(context.Background(), name, dir); err != nil {
			t.Fatal(err)
		}
	}
	reg := agent.NewRegistry()
	reg.Register(&mock.Provider{HostdPath: os.Args[0]})
	tasks := testTasks(db, log, task.Options{DefaultBaseRef: "origin/master", DefaultIsolation: "worktree",
		RepoBaseRef: map[string]string{"web": "origin/main"}},
		func(d *task.Deps) { d.Providers, d.Workspace = reg, ws })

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
	if code != http.StatusOK || resp["default_base_ref"] != "origin/master" {
		t.Fatalf("repositories: %d %v", code, resp)
	}
	got := map[string]any{}
	for _, x := range resp["repositories"].([]any) {
		repo := x.(map[string]any)
		got[repo["name"].(string)] = repo["base_ref"]
		if repo["isolation"] != "worktree" {
			t.Errorf("isolation lost next to base_ref: %v", repo)
		}
	}
	if got["svc"] != "origin/master" || got["web"] != "origin/main" {
		t.Fatalf("effective start points: %v, want svc=origin/master (default) web=origin/main (its own)", got)
	}

	code, resp = call(http.MethodPost, "/tasks", `{"title":"x","repository_id":"web","provider":"mock"}`)
	if code != http.StatusCreated || resp["base_ref"] != "" {
		t.Fatalf("a task that names no start point keeps base_ref empty: %d %v", code, resp)
	}
}
