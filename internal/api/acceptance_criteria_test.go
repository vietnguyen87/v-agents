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

	"github.com/gin-gonic/gin"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/agent/mock"
	"github.com/vietnguyen87/v-agents/internal/gitexec"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
	"github.com/vietnguyen87/v-agents/internal/task"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

// TestCreateTaskWithAcceptanceCriteria covers the acceptance_criteria contract: a valid list
// is cleaned, stored and returned (here and in the task detail), and anything else is a 400.
func TestCreateTaskWithAcceptanceCriteria(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	root, _ := filepath.EvalSymlinks(t.TempDir())
	ws := workspace.NewManager(sqlite.NewRepositoryRepo(db), security.NewPathGuard([]string{root}), gitexec.New(), root)
	reg := agent.NewRegistry()
	reg.Register(&mock.Provider{})
	tasks := testTasks(db, log, task.Options{}, func(d *task.Deps) { d.Providers, d.Workspace = reg, ws })

	s := &Server{d: Deps{Tasks: tasks, Workspace: ws}}
	r := gin.New()
	r.POST("/tasks", s.createTask)
	call := func(criteria any) (int, []byte) {
		b, _ := json.Marshal(map[string]any{"title": "x", "working_dir": root, "provider": "mock", "acceptance_criteria": criteria})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/tasks", strings.NewReader(string(b))))
		return w.Code, w.Body.Bytes()
	}
	var got struct {
		ID       string   `json:"id"`
		Criteria []string `json:"acceptance_criteria"`
	}

	code, raw := call([]string{"  Tests pass\nin CI  ", "<img src=x onerror=alert(1)>"})
	if err := json.Unmarshal(raw, &got); code != http.StatusCreated || err != nil ||
		len(got.Criteria) != 2 || got.Criteria[0] != "Tests pass in CI" || got.Criteria[1] != "<img src=x onerror=alert(1)>" {
		t.Fatalf("create with criteria: %d %s", code, raw)
	}
	stored, err := tasks.Get(t.Context(), got.ID)
	if err != nil || len(stored.AcceptanceCriteria) != 2 {
		t.Fatalf("stored: %q %v", stored.AcceptanceCriteria, err)
	}

	for _, none := range []any{nil, []string{}} {
		code, raw = call(none)
		if code != http.StatusCreated || !strings.Contains(string(raw), `"acceptance_criteria":[]`) {
			t.Errorf("criteria %#v: %d %s, want 201 with []", none, code, raw)
		}
	}

	eleven := make([]string, 11)
	for i := range eleven {
		eleven[i] = "ok"
	}
	for name, bad := range map[string]any{
		"eleven":          eleven,
		"empty":           []string{""},
		"blank":           []string{" \t\n"},
		"301 characters":  []string{strings.Repeat("a", 301)},
		"not an array":    "tests pass",
		"not strings":     []any{1, 2},
		"null element":    []any{nil},
		"nested array":    []any{[]string{"a"}},
		"object elements": []any{map[string]string{"a": "b"}},
	} {
		if code, raw = call(bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d %s, want 400", name, code, raw)
		}
	}
}
