package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/security"
)

// gitCall is one git command as the workspace asked the runner for it.
type gitCall struct {
	mode    string // read, mutate
	dir     string
	args    []string
	config  []string
	env     []string
	timeout time.Duration
}

// recRunner records every git command and answers each with empty output.
type recRunner struct{ calls []gitCall }

func (r *recRunner) Reader(dir string) Git  { return recGit{r, gitCall{mode: "read", dir: dir}} }
func (r *recRunner) Mutator(dir string) Git { return recGit{r, gitCall{mode: "mutate", dir: dir}} }

type recGit struct {
	r *recRunner
	c gitCall
}

func (g recGit) Run(_ int, args ...string) (string, bool, error) {
	c := g.c
	c.args = args
	g.r.calls = append(g.r.calls, c)
	return "", false, nil
}
func (g recGit) Patterned() Git { return g }
func (g recGit) WithEnv(env ...string) Git {
	g.c.env = append(slices.Clone(g.c.env), env...)
	return g
}
func (g recGit) WithConfig(kv ...string) Git {
	g.c.config = append(slices.Clone(g.c.config), kv...)
	return g
}
func (g recGit) WithTimeout(d time.Duration) Git {
	g.c.timeout = d
	return g
}

// Commands that create worktrees or move refs must run with repository hooks off, which
// only the mutating runner guarantees.
func TestWorktreeChangesRunOnTheMutatingRunner(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(root, "app")
	if err := os.Mkdir(repo, 0o700); err != nil {
		t.Fatal(err)
	}
	rec := &recRunner{}
	m := NewManager(nil, security.NewPathGuard([]string{root}), rec, filepath.Join(root, "wt"))

	if _, _, err := m.CreateWorktree(repo, "abcdef12-task", "origin/main"); err != nil {
		t.Fatal(err)
	}
	if len(rec.calls) != 2 {
		t.Fatalf("calls %+v: want worktree add and the checkout", rec.calls)
	}
	for _, c := range rec.calls {
		if c.mode != "mutate" {
			t.Errorf("git %s ran on the %s runner", strings.Join(c.args, " "), c.mode)
		}
	}
	if add := rec.calls[0]; add.dir != repo || !slices.Equal(add.args[:3], []string{"worktree", "add", "--no-checkout"}) || add.args[len(add.args)-1] != "origin/main" {
		t.Errorf("worktree add: %+v", add)
	}
	if co := rec.calls[1]; co.dir != filepath.Join(root, "wt", "app-abcdef12") || co.args[0] != "reset" {
		t.Errorf("checkout must run inside the new worktree: %+v", co)
	}
}

// A fetch must not prompt, run credential helpers or use transports the repository
// configures, and must give up after fetchTimeout.
func TestFetchRefRunsLockedDown(t *testing.T) {
	rec := &recRunner{}
	m := NewManager(nil, security.NewPathGuard(nil), rec, "")
	if err := m.FetchRef("/repo", "origin", "main"); err != nil {
		t.Fatal(err)
	}
	if len(rec.calls) != 1 {
		t.Fatalf("calls %+v", rec.calls)
	}
	c := rec.calls[0]
	if c.mode != "mutate" || c.timeout != fetchTimeout || c.args[0] != "fetch" {
		t.Fatalf("fetch: %+v", c)
	}
	for _, kv := range []string{"credential.helper=", "core.askPass="} {
		if !slices.Contains(c.config, kv) {
			t.Errorf("config %v lacks %s", c.config, kv)
		}
	}
	for _, kv := range []string{"GIT_TERMINAL_PROMPT=0", "GIT_ASKPASS=", fetchProtocols, "GIT_SSH_COMMAND=" + sshFetchCommand} {
		if !slices.Contains(c.env, kv) {
			t.Errorf("env %v lacks %s", c.env, kv)
		}
	}
}

// Repository checks read a repository the agent can configure, so they must use the
// hardened reader, never a mutating runner.
func TestRepositoryChecksUseTheReader(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	rec := &recRunner{}
	m := NewManager(nil, security.NewPathGuard([]string{root}), rec, "")
	m.IsGitRepo(root)
	m.CurrentBranch(root)
	if _, err := m.Git(root, "status", "--porcelain"); err != nil {
		t.Fatal(err)
	}
	if len(rec.calls) != 3 {
		t.Fatalf("calls %+v", rec.calls)
	}
	for _, c := range rec.calls {
		if c.mode != "read" || c.dir != root {
			t.Errorf("git %s ran on the %s runner in %s", strings.Join(c.args, " "), c.mode, c.dir)
		}
	}
}
