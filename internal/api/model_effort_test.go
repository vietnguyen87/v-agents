package api

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/agent/claude"
	"github.com/vietnguyen87/v-agents/internal/agent/codex"
	"github.com/vietnguyen87/v-agents/internal/gitexec"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
	"github.com/vietnguyen87/v-agents/internal/task"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

// TestCreateTaskWithModelAndEffort covers the model and effort contract: the providers list
// says what each provider takes, a task stores and returns its choice, and an effort the
// provider does not list is a 400 naming the provider and the allowed values.
func TestCreateTaskWithModelAndEffort(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	root, _ := filepath.EvalSymlinks(t.TempDir())
	ws := workspace.NewManager(sqlite.NewRepositoryRepo(db), security.NewPathGuard([]string{root}), gitexec.New(), root)
	reg := agent.NewRegistry()
	// Paths that do not exist: the CLIs are never run, only their capabilities read.
	reg.Register(&claude.Provider{Path: filepath.Join(root, "no-claude")})
	reg.Register(&codex.Provider{Path: filepath.Join(root, "no-codex")})
	tasks := testTasks(db, log, task.Options{}, func(d *task.Deps) { d.Providers, d.Workspace = reg, ws })

	s := &Server{d: Deps{Tasks: tasks, Workspace: ws, Providers: reg}}
	r := gin.New()
	r.GET("/providers", s.providers)
	r.POST("/tasks", s.createTask)
	call := func(method, path, body string) (int, []byte) {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return w.Code, w.Body.Bytes()
	}

	code, raw := call(http.MethodGet, "/providers", "")
	var provs []struct {
		Provider string   `json:"provider"`
		Model    bool     `json:"model"`
		Efforts  []string `json:"efforts"`
	}
	if err := json.Unmarshal(raw, &provs); code != http.StatusOK || err != nil || len(provs) != 2 {
		t.Fatalf("providers: %d %s %v", code, raw, err)
	}
	for _, p := range provs {
		want := map[string][]string{"claude": claude.Efforts, "codex": codex.Efforts}[p.Provider]
		if !p.Model || !slices.Equal(p.Efforts, want) {
			t.Errorf("%s: model %t efforts %v, want true %v", p.Provider, p.Model, p.Efforts, want)
		}
	}

	body := func(provider, model, effort string) string {
		b, _ := json.Marshal(map[string]any{"title": "x", "working_dir": root, "provider": provider, "model": model, "effort": effort})
		return string(b)
	}
	var got map[string]any
	code, raw = call(http.MethodPost, "/tasks", body("claude", `my"model;x`, "xhigh"))
	json.Unmarshal(raw, &got)
	if code != http.StatusCreated || got["model"] != `my"model;x` || got["effort"] != "xhigh" {
		t.Fatalf("create with model and effort: %d %s", code, raw)
	}
	code, raw = call(http.MethodPost, "/tasks", body("codex", "", ""))
	json.Unmarshal(raw, &got)
	if code != http.StatusCreated || got["model"] != "" || got["effort"] != "" {
		t.Fatalf("create without them: %d %s", code, raw)
	}

	code, raw = call(http.MethodPost, "/tasks", body("codex", "", "minimal"))
	if want := `provider codex does not take effort \"minimal\" (allowed: ` + strings.Join(codex.Efforts, ", ") + `)`; code != http.StatusBadRequest || !strings.Contains(string(raw), want) {
		t.Fatalf("unlisted effort: %d %s, want 400 with %s", code, raw, want)
	}
	for _, model := range []string{"two words", "-m", strings.Repeat("a", 101), "bell\a"} {
		if code, raw = call(http.MethodPost, "/tasks", body("claude", model, "")); code != http.StatusBadRequest {
			t.Errorf("model %q: %d %s, want 400", model, code, raw)
		}
	}
}
