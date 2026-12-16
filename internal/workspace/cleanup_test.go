package workspace_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/workspace"

	"github.com/vietnguyen87/v-agents/internal/gitexec"
)

type wtFixture struct {
	m                      *workspace.Manager
	repo, wt, branch, base string
}

// newWorktreeFixture makes a repository (ignoring .env and plans/ through a global-style
// excludes file, with an identical .env in the main checkout) and one task worktree.
func newWorktreeFixture(t *testing.T) wtFixture {
	t.Helper()
	repo, base := newRepo(t)
	excl := filepath.Join(t.TempDir(), "exclude")
	write(t, excl, ".env\nplans/\nnested/\n")
	run(t, repo, "config", "core.excludesFile", excl)
	write(t, filepath.Join(repo, ".env"), "TOKEN=main\n")
	root, _ := filepath.EvalSymlinks(t.TempDir())
	m := workspace.NewManager(nil, security.NewPathGuard([]string{repo, root}), gitexec.New(), root)
	f := wtFixture{m: m, repo: repo, wt: filepath.Join(root, "repo-abcd1234"), branch: "agent/abcd1234", base: base}
	run(t, repo, "worktree", "add", "-q", "-b", f.branch, f.wt, base)
	write(t, filepath.Join(f.wt, ".env"), "TOKEN=main\n") // the copy made at launch
	return f
}

func (f wtFixture) preview(t *testing.T) workspace.Preview {
	t.Helper()
	p, err := f.m.PreviewRemoval(f.repo, f.wt, f.branch, f.base)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (f wtFixture) remove(t *testing.T) (workspace.RemoveResult, workspace.Preview, error) {
	t.Helper()
	return f.m.RemoveWorktree(f.repo, f.wt, f.branch, f.base, f.preview(t).LossHash)
}

func (f wtFixture) branchExists(t *testing.T) bool {
	t.Helper()
	_, _, err := gitexec.New().Reader(f.repo).Run(0, "rev-parse", "--verify", "--quiet", "refs/heads/"+f.branch)
	return err == nil
}

func kinds[T any](items []T, kind func(T) string) string {
	var ks []string
	for _, it := range items {
		ks = append(ks, kind(it))
	}
	return strings.Join(ks, ",")
}

func blockerKinds(p workspace.Preview) string {
	return kinds(p.Blockers, func(b workspace.Blocker) string { return b.Kind })
}
func lossKinds(p workspace.Preview) string {
	return kinds(p.Losses, func(l workspace.Loss) string { return l.Path + ":" + l.Kind })
}

func TestRemoveCleanWorktreeDeletesTheEmptyBranch(t *testing.T) {
	f := newWorktreeFixture(t)
	p := f.preview(t)
	if !p.Exists || len(p.Blockers) != 0 || len(p.Losses) != 0 || p.BranchAction != workspace.BranchDelete {
		t.Fatalf("preview %+v", p)
	}
	res, _, err := f.remove(t)
	if err != nil || !res.Removed || !res.BranchDeleted {
		t.Fatalf("got %+v, %v", res, err)
	}
	if _, err := os.Stat(f.wt); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("worktree folder still there")
	}
	if f.branchExists(t) {
		t.Fatal("empty branch kept")
	}
}

func TestBranchWithCommitsIsKept(t *testing.T) {
	f := newWorktreeFixture(t)
	write(t, filepath.Join(f.wt, "work.txt"), "w\n")
	run(t, f.wt, "add", "work.txt")
	run(t, f.wt, "commit", "-q", "-m", "agent work")
	p := f.preview(t)
	if p.BranchAction != workspace.BranchKeep || p.BranchReason != "the branch has commits" || len(p.Losses) != 0 {
		t.Fatalf("preview %+v", p)
	}
	if res, _, err := f.remove(t); err != nil || !res.Removed || res.BranchDeleted || !f.branchExists(t) {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestResetAwayCommitIsALossAndKeepsTheBranch(t *testing.T) {
	f := newWorktreeFixture(t)
	run(t, f.wt, "commit", "-q", "--allow-empty", "-m", "agent work")
	run(t, f.wt, "reset", "-q", "--hard", f.base)
	p := f.preview(t)
	if lossKinds(p) != "HEAD:"+workspace.LossReflog || p.Losses[0].Commits != 1 {
		t.Fatalf("losses %+v", p.Losses)
	}
	if p.BranchAction != workspace.BranchKeep || p.BranchReason != "the branch history has other commits" {
		t.Fatalf("branch %s: %s", p.BranchAction, p.BranchReason)
	}
}

func TestUncommittedAndDetachedWorkBlocksRemoval(t *testing.T) {
	f := newWorktreeFixture(t)
	write(t, filepath.Join(f.wt, "keep.txt"), "changed\n")
	write(t, filepath.Join(f.wt, "new.txt"), "new\n")
	p := f.preview(t)
	if blockerKinds(p) != workspace.BlockUncommitted || strings.Join(p.Blockers[0].Paths, ",") != "keep.txt,new.txt" {
		t.Fatalf("blockers %+v", p.Blockers)
	}
	if _, _, err := f.m.RemoveWorktree(f.repo, f.wt, f.branch, f.base, p.LossHash); !errors.Is(err, workspace.ErrRemovalBlocked) {
		t.Fatalf("removal not refused: %v", err)
	}
	if _, err := os.Stat(filepath.Join(f.wt, "new.txt")); err != nil {
		t.Fatal("untracked file lost")
	}

	g := newWorktreeFixture(t)
	run(t, g.wt, "checkout", "-q", "--detach")
	if p := g.preview(t); len(p.Blockers) != 0 {
		t.Fatalf("detached on a reachable commit must not block: %+v", p.Blockers)
	}
	run(t, g.wt, "commit", "-q", "--allow-empty", "-m", "detached work")
	if p := g.preview(t); blockerKinds(p) != workspace.BlockDetached {
		t.Fatalf("blockers %+v", p.Blockers)
	}
}

func TestIgnoredFilesThatDifferFromTheMainCheckoutAreLosses(t *testing.T) {
	f := newWorktreeFixture(t)
	if p := f.preview(t); len(p.Losses) != 0 {
		t.Fatalf("identical .env must be disposable: %+v", p.Losses)
	}
	write(t, filepath.Join(f.wt, "plans", "r.md"), "report\n")
	run(t, f.repo, "init", "-q", filepath.Join(f.wt, "nested"))
	p := f.preview(t)
	if lossKinds(p) != "nested/:"+workspace.LossNested+",plans/:"+workspace.LossIgnored || p.Losses[1].Files != 1 || p.Losses[1].Bytes != 7 {
		t.Fatalf("losses %+v", p.Losses)
	}
	before := p.LossHash
	if again := f.preview(t); again.LossHash != before {
		t.Fatal("same state, different hash")
	}
	write(t, filepath.Join(f.wt, ".env"), "TOKEN=edited\n")
	p = f.preview(t)
	if lossKinds(p) != ".env:"+workspace.LossIgnored+",nested/:"+workspace.LossNested+",plans/:"+workspace.LossIgnored || p.LossHash == before {
		t.Fatalf("edited .env: %+v", p.Losses)
	}
	// A stale confirmation is refused and nothing is removed.
	if _, _, err := f.m.RemoveWorktree(f.repo, f.wt, f.branch, f.base, before); !errors.Is(err, workspace.ErrPreviewChanged) {
		t.Fatalf("stale hash: %v", err)
	}
	// Touching a lost file changes the hash even with the same size.
	hash := p.LossHash
	os.Chtimes(filepath.Join(f.wt, "plans", "r.md"), time.Now(), time.Now().Add(time.Hour))
	if f.preview(t).LossHash == hash {
		t.Fatal("touch did not change the hash")
	}
	if res, _, err := f.remove(t); err != nil || !res.Removed {
		t.Fatalf("confirmed removal: %+v %v", res, err)
	}
}

func TestPreviewBudgetMarksLargeTrees(t *testing.T) {
	f := newWorktreeFixture(t)
	defer workspace.SetPreviewLimits(1, 0)()
	write(t, filepath.Join(f.wt, "plans", "a.md"), "a\n")
	write(t, filepath.Join(f.wt, "plans", "b.md"), "b\n")
	if p := f.preview(t); lossKinds(p) != "plans/:"+workspace.LossTooLarge {
		t.Fatalf("losses %+v", p.Losses)
	}
}

func TestLocationBlockers(t *testing.T) {
	f := newWorktreeFixture(t)
	link := filepath.Join(filepath.Dir(f.wt), "link")
	os.Symlink(f.wt, link)
	if p, _ := f.m.PreviewRemoval(f.repo, link, f.branch, f.base); blockerKinds(p) != workspace.BlockLocation {
		t.Fatalf("symlinked folder: %+v", p.Blockers)
	}
	if p, _ := f.m.PreviewRemoval(f.repo, f.repo, f.branch, f.base); blockerKinds(p) != workspace.BlockLocation {
		t.Fatalf("main checkout: %+v", p.Blockers)
	}
	stray := filepath.Join(filepath.Dir(f.wt), "stray")
	os.Mkdir(stray, 0o700)
	if p, _ := f.m.PreviewRemoval(f.repo, stray, f.branch, f.base); blockerKinds(p) != workspace.BlockLocation ||
		!strings.Contains(p.Blockers[0].Message, "not a registered worktree") {
		t.Fatalf("unregistered: %+v", p.Blockers)
	}
	if _, _, err := f.m.RemoveWorktree(f.repo, stray, f.branch, f.base, ""); !errors.Is(err, workspace.ErrRemovalBlocked) {
		t.Fatalf("stray folder: %v", err)
	}
}

func TestMissingFolderIsPrunedAndRestored(t *testing.T) {
	f := newWorktreeFixture(t)
	os.RemoveAll(f.wt)
	p := f.preview(t)
	if p.Exists || len(p.Blockers) != 0 || p.BranchAction != workspace.BranchDelete {
		t.Fatalf("preview %+v", p)
	}
	if res, _, err := f.remove(t); err != nil || !res.Removed || !res.BranchDeleted {
		t.Fatalf("got %+v %v", res, err)
	}
	// Branch gone: recreated at the starting commit.
	if err := f.m.RestoreWorktree(f.repo, f.wt, f.branch, f.base); err != nil {
		t.Fatal(err)
	}
	if got := run(t, f.wt, "rev-parse", "--abbrev-ref", "HEAD"); got != f.branch {
		t.Fatalf("restored on %s", got)
	}
	if got := run(t, f.wt, "rev-parse", "HEAD"); got != f.base {
		t.Fatalf("restored at %s", got)
	}
}

func TestRestoreFromBranchAndRefusals(t *testing.T) {
	f := newWorktreeFixture(t)
	run(t, f.wt, "commit", "-q", "--allow-empty", "-m", "agent work")
	tip := run(t, f.wt, "rev-parse", "HEAD")
	if res, _, err := f.remove(t); err != nil || res.BranchDeleted {
		t.Fatalf("got %+v %v", res, err)
	}
	if err := f.m.RestoreWorktree(f.repo, f.wt, f.branch, f.base); err != nil {
		t.Fatal(err)
	}
	if got := run(t, f.wt, "rev-parse", "HEAD"); got != tip {
		t.Fatalf("restored at %s, want branch tip %s", got, tip)
	}
	// Checked out elsewhere: the branch is kept on removal and restore says where.
	if res, _, err := f.remove(t); err != nil || !res.Removed {
		t.Fatalf("got %+v %v", res, err)
	}
	other := filepath.Join(t.TempDir(), "other")
	run(t, f.repo, "worktree", "add", "-q", other, f.branch)
	err := f.m.RestoreWorktree(f.repo, f.wt, f.branch, f.base)
	if err == nil || !strings.Contains(err.Error(), "is checked out at") {
		t.Fatalf("got %v", err)
	}
	// Branch and starting commit both gone.
	if err := f.m.RestoreWorktree(f.repo, f.wt, "agent/gone0000", strings.Repeat("ab", 20)); err == nil ||
		!strings.Contains(err.Error(), "both gone") {
		t.Fatalf("got %v", err)
	}
	if err := f.m.RestoreWorktree(f.repo, filepath.Join(t.TempDir(), "elsewhere"), f.branch, f.base); err == nil {
		t.Fatal("restore outside the worktree folder accepted")
	}
}

func TestBranchCheckedOutElsewhereIsKept(t *testing.T) {
	f := newWorktreeFixture(t)
	run(t, f.wt, "checkout", "-q", "--detach")
	other := filepath.Join(t.TempDir(), "other")
	run(t, f.repo, "worktree", "add", "-q", other, f.branch)
	p := f.preview(t)
	if p.BranchAction != workspace.BranchKeep || !strings.Contains(p.BranchReason, "checked out at") {
		t.Fatalf("branch %s: %s", p.BranchAction, p.BranchReason)
	}
}

func TestNoBaseKeepsTheBranch(t *testing.T) {
	f := newWorktreeFixture(t)
	p, err := f.m.PreviewRemoval(f.repo, f.wt, f.branch, "")
	if err != nil || p.BranchAction != workspace.BranchKeep {
		t.Fatalf("got %+v %v", p, err)
	}
}

func TestPreviewByteBudgetAndLinkedEntries(t *testing.T) {
	f := newWorktreeFixture(t)
	defer workspace.SetPreviewLimits(0, int64(len("TOKEN=main\n"))+1)() // the identical .env fits, plans/ does not
	write(t, filepath.Join(f.wt, "plans", "a.md"), "four\n")
	if p := f.preview(t); lossKinds(p) != "plans/:"+workspace.LossTooLarge {
		t.Fatalf("byte budget: %+v", p.Losses)
	}
	workspace.SetPreviewLimits(0, 512<<20)
	// An ignored link at the top level is compared as a link, never walked.
	g := newWorktreeFixture(t)
	write(t, filepath.Join(g.wt, "plans", "r.md"), "r\n")
	excl := filepath.Join(t.TempDir(), "exclude")
	write(t, excl, ".env\nplans/\nlink\n")
	run(t, g.repo, "config", "core.excludesFile", excl)
	if err := os.Symlink("plans", filepath.Join(g.wt, "link")); err != nil {
		t.Fatal(err)
	}
	p := g.preview(t)
	if lossKinds(p) != "link:"+workspace.LossIgnored+",plans/:"+workspace.LossIgnored || p.Losses[0].Files != 1 {
		t.Fatalf("linked entry: %+v", p.Losses)
	}
}

func TestStatusPathsReadsRenamesInEitherColumn(t *testing.T) {
	got := workspace.StatusPaths("R  new.txt\x00old.txt\x00 R moved.txt\x00orig.txt\x00?? u.txt\x00")
	if strings.Join(got, ",") != "new.txt,moved.txt,u.txt" {
		t.Fatalf("got %q", got)
	}
}
