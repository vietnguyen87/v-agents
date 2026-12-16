package task

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/gitexec"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

// newWorktreeManager returns a manager with real git worktrees for repo. Its tmux binary
// does not exist, so every launch fails right after the worktree is prepared.
// newWorktreeManager returns a manager with real git worktrees for repo. Its terminal
// sessions fail to start, so every launch fails right after the worktree is prepared.
func newWorktreeManager(t *testing.T, repo string) (*Manager, *event.Bus, *recInbox) {
	t.Helper()
	m, bus, inbox := newHookManager(t)
	wtRoot, _ := filepath.EvalSymlinks(t.TempDir())
	guard := security.NewPathGuard([]string{repo})
	guard.AddRoot(wtRoot)
	m.d.Workspace = workspace.NewManager(&memRepoStore{}, guard, gitexec.New(), wtRoot)
	m.d.Providers = newFakeProviders(&fakeProvider{id: "mock", resume: true})
	runnerOf(m).startErr = errors.New("tmux not found")
	return m, bus, inbox
}

// ignoredRepo returns a repository whose global-style ignore file covers .env and plans/.
func ignoredRepo(t *testing.T, include string) string {
	t.Helper()
	repo, _ := repoWithCommit(t)
	excl := filepath.Join(t.TempDir(), "exclude")
	os.WriteFile(excl, []byte(".env\nplans/\n"), 0o600)
	gitT(t, repo, "config", "core.excludesFile", excl)
	os.WriteFile(filepath.Join(repo, ".env"), []byte("TOKEN=main\n"), 0o600)
	if include != "" {
		os.WriteFile(filepath.Join(repo, workspace.IncludeFile), []byte(include), 0o600)
	}
	return repo
}

func addWorktreeTask(t *testing.T, m *Manager, id, repo string, status domain.TaskStatus) domain.Task {
	t.Helper()
	now := time.Now().UTC()
	tk := domain.Task{ID: id, Title: "T " + id, Provider: "mock", Category: "coding", Mode: agent.ModeInteractive,
		Isolation: "worktree", RepoPath: repo, WorkingDir: repo, Status: status, CreatedAt: now, UpdatedAt: now, LastActivityAt: now}
	worldOf(m).putTask(tk)
	return tk
}

func eventsOf(t *testing.T, bus *event.Bus, typ, taskID string) []domain.Event {
	t.Helper()
	all, err := bus.List(context.Background(), event.Query{})
	if err != nil {
		t.Fatal(err)
	}
	var out []domain.Event
	for _, e := range all {
		if e.Type == typ && e.TaskID == taskID {
			out = append(out, e)
		}
	}
	return out
}

func TestLaunchCopiesIncludedFilesAndKeepsTheWorktreeOnFailure(t *testing.T) {
	repo := ignoredRepo(t, ".env\na.txt\n")
	m, bus, _ := newWorktreeManager(t, repo)
	addWorktreeTask(t, m, "wt-launch-1", repo, domain.StatusCreated)
	if _, err := m.Start(context.Background(), "wt-launch-1", "tester"); err == nil {
		t.Fatal("launch should fail without tmux")
	}
	got, _ := m.Get(context.Background(), "wt-launch-1")
	if got.Status != domain.StatusFailed || got.WorktreePath == "" || got.Branch != "agent/wt-launc" || got.WorkingDir != got.WorktreePath {
		t.Fatalf("worktree fields not kept after a failed launch: %+v", got)
	}
	if body, err := os.ReadFile(filepath.Join(got.WorktreePath, ".env")); err != nil || string(body) != "TOKEN=main\n" {
		t.Fatalf(".env not copied: %q %v", body, err)
	}
	warns := eventsOf(t, bus, event.WorktreeWarning, "wt-launch-1")
	if len(warns) != 1 || !strings.Contains(warns[0].Payload, `"kind":"include_copy"`) {
		t.Fatalf("want one include_copy warning, got %+v", warns)
	}
	if d := payloadOf(t, warns[0])["detail"]; d != "a.txt — not gitignored" {
		t.Fatalf("warning detail = %q", d)
	}
}

func TestLaunchWithoutIncludeFileWarnsNothing(t *testing.T) {
	repo := ignoredRepo(t, "")
	m, bus, _ := newWorktreeManager(t, repo)
	addWorktreeTask(t, m, "wt-launch-2", repo, domain.StatusCreated)
	m.Start(context.Background(), "wt-launch-2", "tester")
	if got, _ := m.Get(context.Background(), "wt-launch-2"); got.WorktreePath == "" {
		t.Fatal("no worktree created")
	}
	if w := eventsOf(t, bus, event.WorktreeWarning, "wt-launch-2"); len(w) != 0 {
		t.Fatalf("unexpected warning %+v", w)
	}
}

func TestWarningDetailIsCappedAndRedacted(t *testing.T) {
	lines := make([]string, 60)
	for i := range lines {
		lines[i] = "f — skipped"
	}
	lines[0] = "ghp_" + strings.Repeat("a", 36) + " — not gitignored"
	d := warningDetail(lines)
	if strings.Contains(d, strings.Repeat("a", 36)) {
		t.Fatalf("token not redacted: %s", d)
	}
	if n := strings.Count(d, "\n") + 1; n != maxWarningLines+1 || !strings.HasSuffix(d, "… 10 more") {
		t.Fatalf("got %d lines:\n%s", n, d)
	}
}
