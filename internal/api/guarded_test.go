package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/gitexec"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
	"github.com/vietnguyen87/v-agents/internal/task"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

func TestGuardedDiffEndpoint(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	repo, _ := filepath.EvalSymlinks(t.TempDir())
	gitCmd(t, repo, "init", "-q")
	file := filepath.Join(repo, "my test.go")
	if err := os.WriteFile(file, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	gitCmd(t, repo, "add", ".")
	gitCmd(t, repo, "commit", "-qm", "base")
	if err := os.WriteFile(file, []byte("after"), 0600); err != nil {
		t.Fatal(err)
	}
	ws := workspace.NewManager(sqlite.NewRepositoryRepo(db), security.NewPathGuard([]string{repo}), gitexec.New(), t.TempDir())
	registered, err := ws.AddRepository(t.Context(), "my-app", repo)
	if err != nil {
		t.Fatal(err)
	}
	tasks := testTasks(db, log, task.Options{RepoGuardedPaths: map[string][]string{"my-app": {"**/*.go"}}}, func(d *task.Deps) { d.Workspace = ws })
	s := &Server{d: Deps{Tasks: tasks}}
	r := gin.New()
	r.GET("/api/v1/tasks/:id/diff", s.taskDiff)
	now := time.Now().UTC()
	for id, repoID := range map[string]string{"selected": registered.ID, "plain": ""} {
		seed(t, db, domain.Task{ID: id, Title: id, Provider: "claude", Category: "coding", Mode: agent.ModeInteractive, RepositoryID: repoID, RepoPath: repo, WorkingDir: repo, Status: domain.StatusCompleted, CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/v1/tasks/"+id+"/diff", nil))
		var resp struct {
			Count *int `json:"guarded_count"`
			Files []struct {
				Guarded bool `json:"guarded"`
			} `json:"files"`
		}
		want := 0
		if repoID != "" {
			want = 1
		}
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &resp) != nil || resp.Count == nil || *resp.Count != want || len(resp.Files) != 1 || resp.Files[0].Guarded != (want == 1) {
			t.Errorf("%s: %s", id, w.Body)
		}
	}
}
