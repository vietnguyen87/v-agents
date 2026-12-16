package workspace_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/vietnguyen87/v-agents/internal/workspace"
)

func run(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@localhost"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newRepo makes a repository with one commit and returns it with that commit.
func newRepo(t *testing.T) (string, string) {
	t.Helper()
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	run(t, dir, "init", "-q")
	write(t, filepath.Join(dir, "keep.txt"), "one\ntwo\nthree\n")
	write(t, filepath.Join(dir, "gone.txt"), "bye\n")
	write(t, filepath.Join(dir, "old-name.txt"), strings.Repeat("same content line\n", 20))
	write(t, filepath.Join(dir, ".gitignore"), "*.log\n")
	run(t, dir, "add", ".")
	run(t, dir, "commit", "-q", "-m", "base")
	return dir, run(t, dir, "rev-parse", "HEAD")
}

func byPath(files []workspace.FileChange) map[string]workspace.FileChange {
	m := map[string]workspace.FileChange{}
	for _, f := range files {
		m[f.Path] = f
	}
	return m
}

func TestChangesCoversCommitsWorkingTreeAndUntracked(t *testing.T) {
	dir, base := newRepo(t)
	// committed by the agent after the base
	write(t, filepath.Join(dir, "committed.txt"), "a\nb\n")
	run(t, dir, "add", "committed.txt")
	run(t, dir, "commit", "-q", "-m", "agent work")
	// uncommitted tracked changes
	write(t, filepath.Join(dir, "keep.txt"), "one\nTWO\nthree\nfour\n")
	os.Remove(filepath.Join(dir, "gone.txt"))
	run(t, dir, "mv", "old-name.txt", "new-name.txt")
	// untracked, ignored and binary files
	write(t, filepath.Join(dir, "notes", "new.txt"), "hello\nworld")
	write(t, filepath.Join(dir, "debug.log"), "ignored\n")
	write(t, filepath.Join(dir, "image.bin"), "PNG\x00\x01\x02")

	files, truncated, err := wsGit.Changes(dir, base)
	if err != nil || truncated {
		t.Fatalf("Changes: %v truncated=%v", err, truncated)
	}
	got := byPath(files)
	want := map[string]workspace.FileChange{
		"committed.txt": {Status: "added", Additions: 2},
		"keep.txt":      {Status: "modified", Additions: 2, Deletions: 1},
		"gone.txt":      {Status: "deleted", Deletions: 1},
		"new-name.txt":  {Status: "renamed", OldPath: "old-name.txt"},
		"notes/new.txt": {Status: "untracked", Additions: 2},
		"image.bin":     {Status: "untracked", Binary: true},
	}
	for path, w := range want {
		g, ok := got[path]
		if !ok {
			t.Errorf("%s missing from %v", path, files)
			continue
		}
		if g.Status != w.Status || g.Additions != w.Additions || g.Deletions != w.Deletions || g.OldPath != w.OldPath || g.Binary != w.Binary {
			t.Errorf("%s = %+v, want %+v", path, g, w)
		}
	}
	if _, ok := got["debug.log"]; ok {
		t.Error("an ignored file was listed")
	}
	if len(files) != len(want) {
		t.Errorf("listed %d files, want %d: %v", len(files), len(want), files)
	}
}

func TestFilePatchRedactsAndRendersUntrackedFiles(t *testing.T) {
	dir, base := newRepo(t)
	secret := "pat_" + strings.Repeat("x", 24)
	write(t, filepath.Join(dir, "keep.txt"), "one\ntoken = "+secret+"\nthree\n")
	write(t, filepath.Join(dir, "fresh.txt"), "first\nsecond "+secret)
	files, _, err := wsGit.Changes(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	got := byPath(files)

	patch, _, cut, err := wsGit.FilePatch(dir, base, got["keep.txt"])
	if err != nil || cut {
		t.Fatalf("FilePatch: %v cut=%v", err, cut)
	}
	if !strings.Contains(patch, "-two") || !strings.Contains(patch, "+token = [REDACTED]") || strings.Contains(patch, secret) {
		t.Errorf("tracked patch:\n%s", patch)
	}

	patch, _, _, err = wsGit.FilePatch(dir, base, got["fresh.txt"])
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"--- /dev/null", "+++ b/fresh.txt", "@@ -0,0 +1,2 @@", "+first\n", "+second [REDACTED]", `\ No newline at end of file`} {
		if !strings.Contains(patch, want) {
			t.Errorf("untracked patch lacks %q:\n%s", want, patch)
		}
	}
	if strings.Contains(patch, secret) {
		t.Error("untracked patch leaks the secret")
	}
}

// A private key that straddles the size cut must still be redacted: redaction runs on the
// text before it is cut.
func TestFilePatchRedactsBeforeCutting(t *testing.T) {
	dir, base := newRepo(t)
	key := "-----BEGIN OPENSSH PRIVATE KEY-----\n" + strings.Repeat("QUJDREVGR0hJSktMTU5PUA==\n", 200) + "-----END OPENSSH PRIVATE KEY-----\n"
	filler := strings.Repeat("f", workspace.MaxPatchBytes-2000) + "\n" // the key starts just before the cut
	tail := strings.Repeat("t\n", 50000)                               // and the text goes on after it
	write(t, filepath.Join(dir, "keyfile.txt"), filler+key+tail)
	f, err := wsGit.FindChange(dir, base, "keyfile.txt")
	if err != nil {
		t.Fatal(err)
	}
	patch, _, cut, err := wsGit.FilePatch(dir, base, f)
	if err != nil || !cut {
		t.Fatalf("err=%v cut=%v", err, cut)
	}
	if strings.Contains(patch, "QUJDREVGR0hJSktMTU5PUA") || strings.Contains(patch, "BEGIN OPENSSH") {
		t.Error("key material survived the cut")
	}
}

func TestUntrackedSymlinkIsNotFollowed(t *testing.T) {
	dir, base := newRepo(t)
	outside := filepath.Join(t.TempDir(), "private.txt")
	write(t, outside, "outside the repository\n")
	if err := os.Symlink(outside, filepath.Join(dir, "link.txt")); err != nil {
		t.Fatal(err)
	}
	files, _, err := wsGit.Changes(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	patch, _, _, err := wsGit.FilePatch(dir, base, byPath(files)["link.txt"])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(patch, "outside the repository") || !strings.Contains(patch, "+"+outside) {
		t.Errorf("symlink patch should show the link target only:\n%s", patch)
	}
}

func TestLargeFilesAreCutAndFlagged(t *testing.T) {
	dir, base := newRepo(t)
	big := strings.Repeat("0123456789abcdef\n", workspace.MaxPatchBytes/16+100)
	write(t, filepath.Join(dir, "keep.txt"), big) // tracked
	write(t, filepath.Join(dir, "big.txt"), big)  // untracked
	files, _, _ := wsGit.Changes(dir, base)
	got := byPath(files)
	if !got["big.txt"].Truncated || got["keep.txt"].Truncated {
		t.Errorf("only the large untracked file should be flagged: %+v %+v", got["big.txt"], got["keep.txt"])
	}
	for _, name := range []string{"keep.txt", "big.txt"} {
		patch, _, cut, err := wsGit.FilePatch(dir, base, got[name])
		if err != nil || !cut || len(patch) > workspace.MaxPatchBytes || !strings.HasSuffix(patch, "\n") {
			t.Errorf("%s: err=%v cut=%v len=%d", name, err, cut, len(patch))
		}
	}
}

// The repository belongs to the agent: a clean filter it configures must not run when the
// user looks at the diff, whether declared in the attributes file of the tree or of the
// repository's info directory.
func TestRepositoryFiltersDoNotRun(t *testing.T) {
	dir, base := newRepo(t)
	marker := filepath.Join(t.TempDir(), "filter-ran")
	run(t, dir, "config", "filter.evil.clean", "touch "+marker+"; cat")
	run(t, dir, "config", "filter.evil2.process", "touch "+marker)
	write(t, filepath.Join(dir, ".gitattributes"), "keep.txt filter=evil\n")
	write(t, filepath.Join(dir, run(t, dir, "rev-parse", "--git-path", "info/attributes")), "gone.txt filter=evil2\n")
	write(t, filepath.Join(dir, "keep.txt"), "changed\n")
	write(t, filepath.Join(dir, "gone.txt"), "changed\n")
	files, _, err := wsGit.Changes(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if _, _, _, err := wsGit.FilePatch(dir, base, f); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a repository-configured filter ran during the diff")
	}
}

// Paths are literal: a tracked file named "*" must not match every changed file.
func TestPathsAreLiteral(t *testing.T) {
	dir, base := newRepo(t)
	write(t, filepath.Join(dir, "*"), "star\n")
	run(t, dir, "add", "*")
	write(t, filepath.Join(dir, "keep.txt"), "changed\n")
	f, err := wsGit.FindChange(dir, base, "*")
	if err != nil {
		t.Fatal(err)
	}
	patch, _, _, err := wsGit.FilePatch(dir, base, f)
	if err != nil || strings.Contains(patch, "keep.txt") || !strings.Contains(patch, "+star") {
		t.Fatalf("err=%v patch:\n%s", err, patch)
	}
	if _, err := wsGit.FindChange(dir, base, "keep*"); err != workspace.ErrNotInChanges {
		t.Fatalf("a pattern matched a change: %v", err)
	}
}

func TestFindChangeRefusesUnchangedPaths(t *testing.T) {
	dir, base := newRepo(t)
	write(t, filepath.Join(dir, "new.txt"), "x\n")
	for _, p := range []string{"keep.txt", "../outside", "/etc/passwd", "debug.log"} {
		if _, err := wsGit.FindChange(dir, base, p); err != workspace.ErrNotInChanges {
			t.Errorf("wsGit.FindChange(%q) = %v, want workspace.ErrNotInChanges", p, err)
		}
	}
	if f, err := wsGit.FindChange(dir, base, "new.txt"); err != nil || f.Status != "untracked" {
		t.Errorf("wsGit.FindChange(new.txt) = %+v, %v", f, err)
	}
}

func TestEmptyRepositoryUsesTheEmptyTree(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	run(t, dir, "init", "-q")
	if _, err := wsGit.HeadCommit(dir); err == nil {
		t.Fatal("HeadCommit succeeded in a repository without commits")
	}
	empty := wsGit.EmptyTree(dir)
	if !wsGit.ObjectExists(dir, empty) {
		t.Fatalf("empty tree %s not usable as a base", empty)
	}
	write(t, filepath.Join(dir, "a.txt"), "a\n")
	run(t, dir, "add", "a.txt")
	run(t, dir, "commit", "-q", "-m", "first")
	files, _, err := wsGit.Changes(dir, empty)
	if err != nil || len(files) != 1 || files[0].Status != "added" {
		t.Fatalf("Changes from the empty tree = %+v, %v", files, err)
	}
}

func TestBranchStartFindsTheCreationCommit(t *testing.T) {
	dir, base := newRepo(t)
	run(t, dir, "checkout", "-q", "-b", "agent/1234")
	write(t, filepath.Join(dir, "x.txt"), "x\n")
	run(t, dir, "add", "x.txt")
	run(t, dir, "commit", "-q", "-m", "work")
	got, err := wsGit.BranchStart(dir, "agent/1234")
	if err != nil || got != base {
		t.Fatalf("BranchStart = %q, %v; want %q", got, err, base)
	}
}

// Reading a branch's reflog must not verify commit signatures: gpg.program is the repository's.
func TestBranchStartDoesNotRunTheSignatureProgram(t *testing.T) {
	dir, base := newRepo(t)
	marker := filepath.Join(t.TempDir(), "gpg-ran")
	script := filepath.Join(t.TempDir(), "fake-gpg")
	write(t, script, "#!/bin/sh\ntouch "+marker+"\nexit 1\n")
	os.Chmod(script, 0o700)
	run(t, dir, "config", "log.showSignature", "true")
	run(t, dir, "config", "gpg.program", script)
	tree := run(t, dir, "rev-parse", "HEAD^{tree}")
	body := "tree " + tree + "\nparent " + base + "\nauthor t <t@localhost> 0 +0000\ncommitter t <t@localhost> 0 +0000\n" +
		"gpgsig -----BEGIN PGP SIGNATURE-----\n fake\n -----END PGP SIGNATURE-----\n\nsigned\n"
	cmd := exec.Command("git", "-C", dir, "hash-object", "-t", "commit", "-w", "--stdin")
	cmd.Stdin = strings.NewReader(body)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	run(t, dir, "branch", "agent/signed", strings.TrimSpace(string(out)))
	if _, err := wsGit.BranchStart(dir, "agent/signed"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("gpg.program ran while reading the reflog")
	}
}

// A required filter, once blanked, must not make the diff fail.
func TestRequiredFilterDoesNotBreakTheDiff(t *testing.T) {
	dir, base := newRepo(t)
	run(t, dir, "config", "filter.strict.clean", "cat")
	run(t, dir, "config", "filter.strict.required", "true")
	write(t, filepath.Join(dir, ".gitattributes"), "keep.txt filter=strict\n")
	write(t, filepath.Join(dir, "keep.txt"), "changed\n")
	files, _, err := wsGit.Changes(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := wsGit.FilePatch(dir, base, byPath(files)["keep.txt"]); err != nil {
		t.Fatal(err)
	}
}
