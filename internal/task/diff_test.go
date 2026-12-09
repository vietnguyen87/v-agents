package task

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"personal-ai-workspace/internal/domain"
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
