package workspace_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// The agent can write the repository's config, which the main checkout shares with its
// worktrees. Repository health checks must not run a filesystem monitor it configures.
// Only commands that read the index (status) start the monitor; which runner the other
// checks use is covered by TestRepositoryChecksUseTheReader.
func TestRepositoryChecksRunNoConfiguredFSMonitor(t *testing.T) {
	repo, _ := newRepo(t)
	marker := filepath.Join(t.TempDir(), "fsmonitor-ran")
	hook := filepath.Join(t.TempDir(), "fsmonitor")
	write(t, hook, "#!/bin/sh\ntouch "+marker+"\nexit 1\n")
	if err := os.Chmod(hook, 0o755); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "config", "core.fsmonitor", hook)

	if !wsGit.IsGitRepo(repo) || wsGit.CurrentBranch(repo) == "" {
		t.Fatal("repository not recognised")
	}
	for _, args := range [][]string{{"status", "--porcelain"}, {"stash", "list"}, {"worktree", "list", "--porcelain"}} {
		if _, err := wsGit.Git(repo, args...); err != nil {
			t.Fatalf("git %v: %v", args, err)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("the repository's fsmonitor ran as hostd")
	}
	// Control: plain git does run it, so the check above means something.
	_ = exec.Command("git", "-C", repo, "status", "--porcelain").Run()
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("control: plain git status did not run the fsmonitor")
	}
}
