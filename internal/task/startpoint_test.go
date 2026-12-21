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

// launchInRepo registers clone as repository name (once) and launches a CREATED worktree
// task chosen from that repository, with branchFrom as the task's own start point.
func launchInRepo(t *testing.T, m *Manager, id, name, clone, branchFrom string) domain.Task {
	t.Helper()
	repo, err := wsOf(m).FindRepository(context.Background(), name)
	if err != nil {
		if repo, err = wsOf(m).AddRepository(context.Background(), name, clone); err != nil {
			t.Fatal(err)
		}
	}
	addWorktreeTask(t, m, id, clone, domain.StatusCreated)
	worldOf(m).editTask(id, func(t *domain.Task) { t.RepositoryID, t.BaseRef = repo.ID, branchFrom })
	m.Start(context.Background(), id, "tester")
	got, _ := m.Get(context.Background(), id)
	return got
}

func TestDefaultBaseRefPerRepository(t *testing.T) {
	m, _, _ := newWorktreeManager(t, t.TempDir())
	m.opt.DefaultBaseRef = "origin/master"
	m.opt.RepoBaseRef = map[string]string{"svc": "origin/main"}
	for repo, want := range map[string]string{"svc": "origin/main", "web": "origin/master", "": "origin/master"} {
		if got := m.DefaultBaseRef(repo); got != want {
			t.Errorf("DefaultBaseRef(%q) = %q, want %q", repo, got, want)
		}
	}
	m.opt.DefaultBaseRef = ""
	if got := m.DefaultBaseRef("web"); got != "" {
		t.Errorf("no default and no override: %q, want \"\" (HEAD)", got)
	}
}

func TestStartPointPrecedence(t *testing.T) {
	clone, fresh, feature := featureClone(t)
	m, bus, _ := newWorktreeManager(t, filepath.Dir(clone))
	m.opt.DefaultBaseRef = "origin/master"
	m.opt.RepoBaseRef = map[string]string{"svc": "feat/mine"}

	// 1. The task's branch_from wins over the repository's base_ref.
	got := launchInRepo(t, m, "prec-1-task", "svc", clone, "origin/master")
	if headOf(t, got.WorktreePath) != fresh || got.BaseRef != "origin/master" {
		t.Fatalf("task's branch_from: worktree at %s (base_ref %q), want %s", headOf(t, got.WorktreePath), got.BaseRef, fresh)
	}
	// 2. Without one, the repository's base_ref wins over default_base_ref.
	got = launchInRepo(t, m, "prec-2-repo", "svc", clone, "")
	if headOf(t, got.WorktreePath) != feature {
		t.Fatalf("repository's base_ref: worktree at %s, want feat/mine %s", headOf(t, got.WorktreePath), feature)
	}
	if got.BaseRef != "" {
		t.Fatalf("the task's base_ref is what the user asked for, not the repository's: %q", got.BaseRef)
	}
	// 3. A repository without base_ref uses default_base_ref.
	m.opt.RepoBaseRef = map[string]string{"other": "feat/mine"}
	got = launchInRepo(t, m, "prec-3-default", "svc", clone, "")
	if headOf(t, got.WorktreePath) != fresh {
		t.Fatalf("default_base_ref: worktree at %s, want origin/master %s", headOf(t, got.WorktreePath), fresh)
	}
	for _, id := range []string{"prec-1-task", "prec-2-repo", "prec-3-default"} {
		if w := eventsOf(t, bus, event.WorktreeWarning, id); len(w) != 0 {
			t.Fatalf("%s: unexpected warning %+v", id, w)
		}
	}
}

func TestRepositoryBaseRefIsFetchedFirst(t *testing.T) {
	clone, fresh, _ := featureClone(t)
	m, bus, _ := newWorktreeManager(t, filepath.Dir(clone))
	m.opt.RepoBaseRef = map[string]string{"svc": "origin/master"} // no default_base_ref: HEAD
	got := launchInRepo(t, m, "repo-fetch-1", "svc", clone, "")
	if got.WorktreePath == "" || headOf(t, got.WorktreePath) != fresh {
		t.Fatalf("want a worktree at the freshly fetched origin/master %s: %+v", fresh, got)
	}
	if w := eventsOf(t, bus, event.WorktreeWarning, "repo-fetch-1"); len(w) != 0 {
		t.Fatalf("unexpected warning %+v", w)
	}
}

func TestRepositoryBaseRefFetchFailureUsesTheLocalRef(t *testing.T) {
	clone, _, _ := featureClone(t)
	local := gitT(t, clone, "rev-parse", "origin/master")
	gitT(t, clone, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "gone.git"))
	m, bus, _ := newWorktreeManager(t, filepath.Dir(clone))
	m.opt.DefaultBaseRef = "feat/mine"
	m.opt.RepoBaseRef = map[string]string{"svc": "origin/master"}
	got := launchInRepo(t, m, "repo-nofetch-1", "svc", clone, "")
	if got.WorktreePath == "" || headOf(t, got.WorktreePath) != local {
		t.Fatalf("want a worktree at the local origin/master %s: %+v", local, got)
	}
	ev := eventsOf(t, bus, event.WorktreeWarning, "repo-nofetch-1")
	if len(ev) != 1 || !strings.Contains(ev[0].Payload, `"kind":"base_fetch"`) {
		t.Fatalf("want one base_fetch warning: %+v", ev)
	}
}

func TestMissingRepositoryBaseRefStartsFromHeadWithAWarning(t *testing.T) {
	clone, _, feature := featureClone(t)
	m, bus, _ := newWorktreeManager(t, filepath.Dir(clone))
	m.opt.DefaultBaseRef = "origin/master"
	m.opt.RepoBaseRef = map[string]string{"svc": "origin/nope"}
	got := launchInRepo(t, m, "repo-noref-1", "svc", clone, "")
	// The launch itself fails later in this harness (no tmux); it must not fail on the start point.
	if strings.Contains(got.StatusReason, "start point") || got.WorktreePath == "" || headOf(t, got.WorktreePath) != feature {
		t.Fatalf("want a worktree at the main checkout's HEAD %s, not a failed launch: %+v", feature, got)
	}
	ev := eventsOf(t, bus, event.WorktreeWarning, "repo-noref-1")
	if len(ev) != 1 || !strings.Contains(ev[0].Payload, `"kind":"base_ref_missing"`) || !strings.Contains(ev[0].Message, "origin/nope") {
		t.Fatalf("want one base_ref_missing warning naming origin/nope: %+v", ev)
	}
}
