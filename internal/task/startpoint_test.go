package task

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

// featureClone returns a clone of a bare origin whose master has moved on since the clone
// last fetched, with the clone's main checkout on a feature branch holding a commit origin
// lacks: the situation where branching from HEAD carries someone's unrelated work.
func featureClone(t *testing.T) (clone, freshMaster, featureHead string) {
	t.Helper()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	origin := filepath.Join(root, "origin.git")
	gitT(t, root, "init", "-q", "--bare", "-b", "master", origin)
	pusher := filepath.Join(root, "pusher")
	gitT(t, root, "clone", "-q", origin, pusher)
	gitT(t, pusher, "commit", "-q", "--allow-empty", "-m", "base")
	gitT(t, pusher, "push", "-q", "origin", "HEAD:master")
	clone = filepath.Join(root, "clone")
	gitT(t, root, "clone", "-q", origin, clone)
	gitT(t, clone, "checkout", "-q", "-b", "feat/mine")
	gitT(t, clone, "commit", "-q", "--allow-empty", "-m", "local feature")
	gitT(t, pusher, "commit", "-q", "--allow-empty", "-m", "upstream")
	gitT(t, pusher, "push", "-q", "origin", "HEAD:master")
	return clone, gitT(t, pusher, "rev-parse", "HEAD"), gitT(t, clone, "rev-parse", "HEAD")
}

// launchWorktree starts a CREATED worktree task (the launch itself fails without tmux,
// after the worktree is prepared) and returns the task as stored.
func launchWorktree(t *testing.T, m *Manager, id, repo, baseRef string) domain.Task {
	t.Helper()
	addWorktreeTask(t, m, id, repo, domain.StatusCreated)
	if baseRef != "" {
		worldOf(m).editTask(id, func(t *domain.Task) { t.BaseRef = baseRef })
	}
	m.Start(context.Background(), id, "tester")
	got, _ := m.Get(context.Background(), id)
	return got
}

func headOf(t *testing.T, dir string) string { return gitT(t, dir, "rev-parse", "HEAD") }

func TestWorktreeStartsFromFreshlyFetchedDefault(t *testing.T) {
	clone, fresh, _ := featureClone(t)
	m, bus, _ := newWorktreeManager(t, filepath.Dir(clone))
	m.opt.DefaultBaseRef = "origin/master"
	got := launchWorktree(t, m, "sp-fresh-1", clone, "")
	if got.WorktreePath == "" {
		t.Fatalf("no worktree: %+v", got)
	}
	if h := headOf(t, got.WorktreePath); h != fresh {
		t.Fatalf("worktree starts at %s, want freshly fetched origin/master %s", h, fresh)
	}
	if w := eventsOf(t, bus, event.WorktreeWarning, "sp-fresh-1"); len(w) != 0 {
		t.Fatalf("unexpected warning %+v", w)
	}
}

func TestFetchFailureFallsBackToTheLocalRefWithAWarning(t *testing.T) {
	clone, _, _ := featureClone(t)
	local := gitT(t, clone, "rev-parse", "origin/master") // as last fetched, before upstream moved
	gitT(t, clone, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	m, bus, _ := newWorktreeManager(t, filepath.Dir(clone))
	m.opt.DefaultBaseRef = "origin/master"
	got := launchWorktree(t, m, "sp-nofetch-1", clone, "")
	if got.WorktreePath == "" || headOf(t, got.WorktreePath) != local {
		t.Fatalf("want a worktree at the local origin/master %s: %+v", local, got)
	}
	ev := eventsOf(t, bus, event.WorktreeWarning, "sp-nofetch-1")
	if len(ev) != 1 || !strings.Contains(ev[0].Payload, `"kind":"base_fetch"`) {
		t.Fatalf("event kind: %+v", ev)
	}
	if d, _ := payloadOf(t, ev[0])["detail"].(string); !strings.Contains(d, "Fetch failed:") || !strings.Contains(d, local[:10]) {
		t.Fatalf("want a base_fetch warning naming the reason and commit: %q", d)
	}
}

func TestMissingDefaultRefStartsFromHeadWithAWarning(t *testing.T) {
	repo, _ := repoWithCommit(t) // no remote at all
	m, bus, _ := newWorktreeManager(t, repo)
	m.opt.DefaultBaseRef = "origin/master"
	got := launchWorktree(t, m, "sp-noref-1", repo, "")
	if got.WorktreePath == "" || headOf(t, got.WorktreePath) != headOf(t, repo) {
		t.Fatalf("want a worktree at HEAD: %+v", got)
	}
	ev := eventsOf(t, bus, event.WorktreeWarning, "sp-noref-1")
	if len(ev) != 1 || !strings.Contains(ev[0].Payload, `"kind":"base_ref_missing"`) {
		t.Fatalf("want one base_ref_missing warning: %+v", ev)
	}
}

func TestChosenStartPoint(t *testing.T) {
	clone, fresh, feature := featureClone(t)
	m, _, _ := newWorktreeManager(t, filepath.Dir(clone))
	m.opt.DefaultBaseRef = "origin/master"
	if got := launchWorktree(t, m, "chosen-1-local", clone, "feat/mine"); headOf(t, got.WorktreePath) != feature {
		t.Fatalf("local branch: worktree not at %s", feature)
	}
	if got := launchWorktree(t, m, "chosen-2-remote", clone, "origin/master"); headOf(t, got.WorktreePath) != fresh {
		t.Fatalf("remote ref: worktree not at fetched %s", fresh)
	}
	// A start point that disappeared before launch fails the launch, without a worktree.
	got := launchWorktree(t, m, "chosen-3-gone", clone, "feat/deleted")
	if got.Status != domain.StatusFailed || got.WorktreePath != "" || !strings.Contains(got.StatusReason, "feat/deleted") {
		t.Fatalf("want FAILED naming the ref, no worktree: %+v", got)
	}
}

func TestNoWorktreeMeansNoStartPoint(t *testing.T) {
	clone, _, feature := featureClone(t)
	gitT(t, clone, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	m, bus, _ := newWorktreeManager(t, filepath.Dir(clone))
	m.opt.DefaultBaseRef = "origin/master"
	tk := addWorktreeTask(t, m, "sp-none-1", clone, domain.StatusCreated)
	worldOf(m).editTask(tk.ID, func(t *domain.Task) { t.Isolation = "none" })
	m.Start(context.Background(), "sp-none-1", "tester")
	got, _ := m.Get(context.Background(), "sp-none-1")
	if got.WorktreePath != "" || headOf(t, clone) != feature {
		t.Fatalf("isolation none must use the main checkout untouched: %+v", got)
	}
	if w := eventsOf(t, bus, event.WorktreeWarning, "sp-none-1"); len(w) != 0 {
		t.Fatalf("no fetch, so no warning expected: %+v", w)
	}
}

func TestCreateIsolationDefaults(t *testing.T) {
	clone, _, _ := featureClone(t)
	plain, _ := filepath.EvalSymlinks(t.TempDir())
	m, _, _ := newWorktreeManager(t, filepath.Dir(clone))
	wsOf(m).Guard().AddRoot(plain)
	if _, err := wsOf(m).AddRepository(context.Background(), "svc", clone); err != nil {
		t.Fatal(err)
	}
	create := func(repoID, dir, isolation string) domain.Task {
		t.Helper()
		tk, err := m.Create(context.Background(), CreateRequest{Title: "x", RepositoryID: repoID, WorkingDir: dir, Provider: "mock",
			Mode: agent.ModeInteractive, Isolation: isolation}, "tester")
		if err != nil {
			t.Fatal(err)
		}
		return tk
	}
	if got := create("svc", "", "").Isolation; got != "auto" {
		t.Errorf("no configuration: %s, want auto as before", got)
	}
	m.opt.DefaultIsolation = "worktree"
	if got := create("svc", "", "").Isolation; got != "worktree" {
		t.Errorf("default: %s", got)
	}
	m.opt.RepoIsolation = map[string]string{"svc": "none"}
	if got := create("svc", "", "").Isolation; got != "none" {
		t.Errorf("repository override: %s", got)
	}
	if got := create("svc", "", "auto").Isolation; got != "auto" {
		t.Errorf("explicit choice must win: %s", got)
	}
	if got := create("", plain, "").Isolation; got != "auto" {
		t.Errorf("non-git directory with a worktree default: %s, want auto", got)
	}
	if _, err := m.Create(context.Background(), CreateRequest{Title: "x", WorkingDir: plain, Provider: "mock", Isolation: "worktree"}, "tester"); err == nil {
		t.Error("explicit worktree outside a repository must still be refused")
	}
}

func TestCreateBranchFrom(t *testing.T) {
	clone, _, _ := featureClone(t)
	m, _, _ := newWorktreeManager(t, filepath.Dir(clone))
	req := func(branch, isolation string) (domain.Task, error) {
		return m.Create(context.Background(), CreateRequest{Title: "x", WorkingDir: clone, Provider: "mock", Mode: agent.ModeInteractive,
			Isolation: isolation, BranchFrom: branch}, "tester")
	}
	for _, ok := range []string{"feat/mine", " origin/master ", gitT(t, clone, "rev-parse", "HEAD~1")} {
		tk, err := req(ok, "worktree")
		if err != nil || tk.BaseRef != strings.TrimSpace(ok) {
			t.Errorf("%q: %v (base_ref %q)", ok, err, tk.BaseRef)
		}
	}
	for _, bad := range []string{"nope", "origin/nope", "origin/HEAD", "-x", "--all", strings.Repeat("a", 201)} {
		if _, err := req(bad, "worktree"); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, iso := range []string{"none", "auto"} {
		if _, err := req("feat/mine", iso); err == nil || !strings.Contains(err.Error(), "worktree") {
			t.Errorf("branch from with isolation %s: %v", iso, err)
		}
	}
}
