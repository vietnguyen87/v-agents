package task

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@localhost"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// repoWithCommit returns a repository with one commit and that commit.
func repoWithCommit(t *testing.T) (string, string) {
	t.Helper()
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	gitT(t, dir, "init", "-q")
	os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\n"), 0o600)
	gitT(t, dir, "add", "a.txt")
	gitT(t, dir, "commit", "-q", "-m", "base")
	return dir, gitT(t, dir, "rev-parse", "HEAD")
}

func TestDiffTargetUsesTheRecordedBase(t *testing.T) {
	dir, base := repoWithCommit(t)
	gitT(t, dir, "commit", "-q", "--allow-empty", "-m", "agent work")
	tg, err := diffTarget(realGit(), domain.Task{WorkingDir: dir, BaseCommit: base})
	if err != nil || tg.base != base || tg.source != BaseTaskStart || tg.note != "" {
		t.Fatalf("got %+v, %v", tg, err)
	}
}

func TestDiffTargetFallsBackToTheBranchStartForOlderWorktreeTasks(t *testing.T) {
	repo, base := repoWithCommit(t)
	wt := filepath.Join(t.TempDir(), "wt")
	gitT(t, repo, "worktree", "add", "-q", "-b", "agent/abcd1234", wt, "HEAD")
	gitT(t, wt, "commit", "-q", "--allow-empty", "-m", "agent work")
	tg, err := diffTarget(realGit(), domain.Task{WorkingDir: wt, WorktreePath: wt, Branch: "agent/abcd1234"})
	if err != nil || tg.base != base || tg.source != BaseBranchStart {
		t.Fatalf("got %+v, %v; want base %s", tg, err, base)
	}
}

func TestDiffTargetExplainsAMissingOrUnknownBase(t *testing.T) {
	dir, _ := repoWithCommit(t)
	head := gitT(t, dir, "rev-parse", "HEAD")
	for name, task := range map[string]domain.Task{
		"unknown": {WorkingDir: dir},
		"missing": {WorkingDir: dir, BaseCommit: strings.Repeat("ab", 20)},
	} {
		tg, err := diffTarget(realGit(), task)
		if err != nil || tg.base != head || tg.source != BaseHead || !strings.Contains(tg.note, "Only uncommitted changes") {
			t.Errorf("%s: got %+v, %v", name, tg, err)
		}
		if name == "missing" && !strings.Contains(tg.note, "no longer exists") {
			t.Errorf("missing base not explained: %q", tg.note)
		}
	}
}

func TestDiffTargetErrors(t *testing.T) {
	gone := filepath.Join(t.TempDir(), "removed-worktree")
	plain := t.TempDir()
	for name, c := range map[string]struct {
		task domain.Task
		want error
	}{
		"no working dir": {domain.Task{}, ErrInvalidState},
		"removed":        {domain.Task{WorkingDir: gone}, ErrWorkdirGone},
		"not a repo":     {domain.Task{WorkingDir: plain}, ErrInvalidState},
	} {
		if _, err := diffTarget(realGit(), c.task); !errors.Is(err, c.want) {
			t.Errorf("%s: err = %v, want %v", name, err, c.want)
		}
	}
}

// Reading one file's diff is audited with its path; listing the changed files is not, and
// neither is a refused path.
func TestDiffFileAuditsTheFileViewOnly(t *testing.T) {
	dir, base := repoWithCommit(t)
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("a\nb\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	m := newTestManager(t, func(d *Deps, _ *Options) { d.Workspace = realGit() })
	worldOf(m).putTask(domain.Task{ID: "diff0001-view", Title: "T", Provider: "mock", WorkingDir: dir, BaseCommit: base})
	ctx := context.Background()

	if _, err := m.Diff(ctx, "diff0001-view"); err != nil {
		t.Fatal(err)
	}
	if a := worldOf(m).auditsOf("task.diff_view"); len(a) != 0 {
		t.Fatalf("file list audited: %+v", a)
	}
	if _, err := m.DiffFile(ctx, "diff0001-view", "untouched.txt", "phone"); err == nil {
		t.Fatal("a path outside the changes was served")
	}
	f, err := m.DiffFile(ctx, "diff0001-view", "a.txt", "phone")
	if err != nil || !strings.Contains(f.Patch, "+b") {
		t.Fatalf("got %+v, %v", f, err)
	}
	a := worldOf(m).auditsOf("task.diff_view")
	if len(a) != 1 || a[0] != (auditEntry{"phone", "task.diff_view", "diff0001-view", "path=a.txt"}) {
		t.Fatalf("audits = %+v", a)
	}
}
