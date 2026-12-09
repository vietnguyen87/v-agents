package workspace_test

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func fingerprint(t *testing.T, dir, head string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	fp, err := wsGit.Fingerprint(ctx, dir, head)
	if err != nil || fp == "" {
		t.Fatalf("fingerprint: %q %v", fp, err)
	}
	return fp
}

func TestFingerprintTracksWorkTreeNotIndexOrCommits(t *testing.T) {
	dir, head := newRepo(t)
	write(t, filepath.Join(dir, "keep.txt"), "edited\n")
	write(t, filepath.Join(dir, "new.txt"), "untracked\n")
	fp := fingerprint(t, dir, head)
	if again := fingerprint(t, dir, head); again != fp {
		t.Fatal("no change gave a different fingerprint")
	}
	write(t, filepath.Join(dir, "debug.log"), "ignored\n")
	if got := fingerprint(t, dir, head); got != fp {
		t.Fatal("an ignored file changed the fingerprint")
	}
	run(t, dir, "add", "-A")
	if got := fingerprint(t, dir, head); got != fp {
		t.Fatal("git add of the same content changed the fingerprint")
	}
	run(t, dir, "commit", "-q", "-m", "x")
	if got := fingerprint(t, dir, head); got != fp {
		t.Fatal("git commit of the same content changed the fingerprint (against the recorded head)")
	}
	write(t, filepath.Join(dir, "keep.txt"), "edited again\n")
	if got := fingerprint(t, dir, head); got == fp {
		t.Fatal("an edit did not change the fingerprint")
	}
	write(t, filepath.Join(dir, "keep.txt"), "edited\n")
	if got := fingerprint(t, dir, head); got != fp {
		t.Fatal("restoring the content did not restore the fingerprint")
	}
	write(t, filepath.Join(dir, "another.txt"), "x\n")
	if got := fingerprint(t, dir, head); got == fp {
		t.Fatal("a new untracked file did not change the fingerprint")
	}
}

func TestFingerprintRunsNoRepositoryPrograms(t *testing.T) {
	dir, head := newRepo(t)
	marker := filepath.Join(t.TempDir(), "program-ran")
	run(t, dir, "config", "diff.evil.textconv", "touch "+marker+"; cat")
	run(t, dir, "config", "diff.evil.command", "touch "+marker)
	run(t, dir, "config", "filter.evil.clean", "touch "+marker+"; cat")
	write(t, filepath.Join(dir, ".gitattributes"), "keep.txt diff=evil filter=evil\ngone.txt diff=evil\n")
	write(t, filepath.Join(dir, "keep.txt"), "changed\n")
	write(t, filepath.Join(dir, "gone.txt"), "changed\n")
	fingerprint(t, dir, head)
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a repository-configured program ran during the fingerprint")
	}
}

func TestFingerprintDoesNotFollowLinksOrBlock(t *testing.T) {
	dir, head := newRepo(t)
	fifo := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	os.Symlink(fifo, filepath.Join(dir, "to-fifo"))
	os.Symlink("/dev/zero", filepath.Join(dir, "to-zero"))
	if err := syscall.Mkfifo(filepath.Join(dir, "local-fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	fingerprint(t, dir, head)
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("took %s", d)
	}
}

func TestFingerprintWithoutCommitsAndDeadline(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	run(t, dir, "init", "-q")
	write(t, filepath.Join(dir, "a.txt"), "a\n")
	head := wsGit.HeadOrEmptyTree(dir)
	if head != wsGit.EmptyTree(dir) {
		t.Fatalf("head = %q, want the empty tree", head)
	}
	fp := fingerprint(t, dir, head)
	write(t, filepath.Join(dir, "a.txt"), "b\n")
	if fingerprint(t, dir, head) == fp {
		t.Fatal("edit not seen without commits")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if fp, err := wsGit.Fingerprint(ctx, dir, head); err == nil || fp != "" {
		t.Fatalf("ended context: %q %v", fp, err)
	}
}
