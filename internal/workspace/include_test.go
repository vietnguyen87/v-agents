package workspace_test

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/workspace"

	"github.com/vietnguyen87/v-agents/internal/gitexec"
)

// includeRepo returns a repository whose ignore rules (a core.excludesFile, as with a
// global gitignore) cover the local files an agent needs, plus a fresh worktree of it.
func includeRepo(t *testing.T, include string) (repo, wt string) {
	t.Helper()
	repo, _ = newRepo(t)
	excl := filepath.Join(t.TempDir(), "exclude")
	write(t, excl, ".env\nsecrets/\nCLAUDE.md\nlink\nnested/\nbig/\n")
	run(t, repo, "config", "core.excludesFile", excl)
	write(t, filepath.Join(repo, "tracked.txt"), "tracked\n")
	run(t, repo, "add", "tracked.txt")
	run(t, repo, "commit", "-q", "-m", "tracked")
	write(t, filepath.Join(repo, ".env"), "TOKEN=x\n")
	write(t, filepath.Join(repo, "CLAUDE.md"), "rules\n")
	write(t, filepath.Join(repo, "secrets", "a", "b.json"), "{}\n")
	write(t, filepath.Join(repo, "plain.txt"), "untracked, not ignored\n")
	if err := os.Symlink("/etc/hosts", filepath.Join(repo, "link")); err != nil {
		t.Fatal(err)
	}
	run(t, repo, "init", "-q", filepath.Join(repo, "nested"))
	write(t, filepath.Join(repo, "nested", "n.txt"), "n\n")
	if include != "" {
		write(t, filepath.Join(repo, workspace.IncludeFile), include)
	}
	parent, _ := filepath.EvalSymlinks(t.TempDir())
	wt = filepath.Join(parent, "wt")
	run(t, repo, "worktree", "add", "-q", "-b", "agent/test", wt, "HEAD")
	return repo, wt
}

func reasons(r workspace.IncludeResult) map[string]string {
	m := map[string]string{}
	for _, s := range r.Skipped {
		m[s.Path] = s.Reason
	}
	return m
}

func TestCopyIncludedCopiesIgnoredLiteralPaths(t *testing.T) {
	repo, wt := includeRepo(t, "# agent files\n.env\nCLAUDE.md\nsecrets/\n\ntracked.txt\nplain.txt\nmissing.txt\nlink\nnested/\n*.local\n!x\n../up\n/abs\n")
	res, err := wsGit.CopyIncluded(repo, wt)
	if err != nil {
		t.Fatal(err)
	}
	for _, rel := range []string{".env", "CLAUDE.md", "secrets/a/b.json"} {
		got, err := os.ReadFile(filepath.Join(wt, rel))
		want, _ := os.ReadFile(filepath.Join(repo, rel))
		if err != nil || string(got) != string(want) {
			t.Fatalf("%s not copied: %v", rel, err)
		}
	}
	if fi, _ := os.Stat(filepath.Join(wt, ".env")); fi.Mode().Perm() != 0o600 {
		t.Fatalf(".env mode %v, want 0600", fi.Mode().Perm())
	}
	if res.Copied != 3 || res.Bytes != int64(len("TOKEN=x\n")+len("rules\n")+len("{}\n")) {
		t.Fatalf("copied %d files / %d bytes", res.Copied, res.Bytes)
	}
	want := map[string]string{"tracked.txt": "not gitignored", "plain.txt": "not gitignored", "missing.txt": workspace.SkipMissing,
		"link": "symbolic link", "nested": "nested repository"}
	if got := reasons(res); len(got) != len(want) {
		t.Fatalf("skipped %v, want %v", got, want)
	} else {
		for p, r := range want {
			if got[p] != r {
				t.Fatalf("%s: reason %q, want %q (all: %v)", p, got[p], r, got)
			}
		}
	}
	if !slices.Equal(res.Unsupported, []string{"*.local", "!x", "../up", "/abs"}) {
		t.Fatalf("unsupported %v", res.Unsupported)
	}
	if _, err := os.Lstat(filepath.Join(wt, "link")); err == nil {
		t.Fatal("symbolic link copied")
	}
	if _, err := os.Lstat(filepath.Join(wt, "nested")); err == nil {
		t.Fatal("nested repository copied")
	}
	if len(res.Lines()) == 0 {
		t.Fatal("skips should warn")
	}
	lines := strings.Join(res.Lines(), "\n")
	if strings.Contains(lines, "missing.txt") || !strings.Contains(lines, "tracked.txt — not gitignored") {
		t.Fatalf("warning lines:\n%s", lines)
	}
}

func TestCopyIncludedNeverOverwrites(t *testing.T) {
	repo, wt := includeRepo(t, ".env\n")
	write(t, filepath.Join(wt, ".env"), "agent's own\n")
	res, err := wsGit.CopyIncluded(repo, wt)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(wt, ".env")); string(got) != "agent's own\n" {
		t.Fatalf("overwritten: %q", got)
	}
	if res.Copied != 0 || reasons(res)[".env"] != "already in worktree" {
		t.Fatalf("got %+v", res)
	}
}

func TestCopyIncludedCapCopiesNothing(t *testing.T) {
	repo, wt := includeRepo(t, ".env\nsecrets/\n")
	defer workspace.SetIncludeLimits(1, 100<<20)()
	res, err := wsGit.CopyIncluded(repo, wt)
	if err != nil || !res.CapHit || res.Copied != 0 {
		t.Fatalf("files cap: %+v, %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(wt, ".env")); err == nil {
		t.Fatal("copied despite the cap")
	}
	workspace.SetIncludeLimits(1000, 4)
	if res, err := wsGit.CopyIncluded(repo, wt); err != nil || !res.CapHit || res.Copied != 0 || len(res.Lines()) == 0 {
		t.Fatalf("bytes cap: %+v, %v", res, err)
	}
}

func TestCopyIncludedWithoutIncludeFile(t *testing.T) {
	repo, wt := includeRepo(t, "")
	res, err := wsGit.CopyIncluded(repo, wt)
	if err != nil || res.Copied != 0 || len(res.Lines()) > 0 {
		t.Fatalf("got %+v, %v", res, err)
	}
	// Only missing paths: nothing copied and nothing worth a warning.
	write(t, filepath.Join(repo, workspace.IncludeFile), "missing.txt\n")
	if res, err := wsGit.CopyIncluded(repo, wt); err != nil || len(res.Lines()) > 0 {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestCopyIncludedRefusesALinkedIncludeFile(t *testing.T) {
	repo, wt := includeRepo(t, "")
	list := filepath.Join(t.TempDir(), "list")
	write(t, list, ".env\n")
	if err := os.Symlink(list, filepath.Join(repo, workspace.IncludeFile)); err != nil {
		t.Fatal(err)
	}
	if _, err := wsGit.CopyIncluded(repo, wt); err == nil {
		t.Fatal("a symbolic-link include file must not be read")
	}
	if _, err := os.Stat(filepath.Join(wt, ".env")); err == nil {
		t.Fatal("copied through a linked include file")
	}
}

func TestLiteralPath(t *testing.T) {
	for line, want := range map[string]string{"a": "a", "a/b/": "a/b", "./x": "x", ".claude/settings.local.json": ".claude/settings.local.json"} {
		if got, ok := workspace.LiteralPath(line); !ok || got != want {
			t.Errorf("%q -> %q %v, want %q", line, got, ok, want)
		}
	}
	for _, line := range []string{"*.env", "a?", "[ab]", "!a", "/abs", "../a", "a/../../b", ".", ".git", ".git/config", "nested/.git", "x/.GIT/hooks", `a\b`} {
		if got, ok := workspace.LiteralPath(line); ok {
			t.Errorf("%q accepted as %q", line, got)
		}
	}
}

func TestCopyIncludedCapCoversListedFiles(t *testing.T) {
	repo, wt := includeRepo(t, ".env\nCLAUDE.md\n")
	defer workspace.SetIncludeLimits(1, 100<<20)()
	if res, err := wsGit.CopyIncluded(repo, wt); err != nil || !res.CapHit || res.Copied != 0 {
		t.Fatalf("files cap: %+v, %v", res, err)
	}
	workspace.SetIncludeLimits(1000, 4)
	if res, err := wsGit.CopyIncluded(repo, wt); err != nil || !res.CapHit || res.Copied != 0 {
		t.Fatalf("bytes cap: %+v, %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(wt, ".env")); err == nil {
		t.Fatal("copied despite the cap")
	}
}

func TestCopyIncludedReadsColonLiterally(t *testing.T) {
	// ":.env" is not ignored; as a pathspec it would be read as ".env", which is.
	repo, wt := includeRepo(t, ":.env\n")
	write(t, filepath.Join(repo, ":.env"), "x\n")
	res, err := wsGit.CopyIncluded(repo, wt)
	if err != nil || res.Copied != 0 || reasons(res)[":.env"] != "not gitignored" {
		t.Fatalf("got %+v, %v", res, err)
	}
}

func TestCreateWorktreeRunsNoRepositoryHook(t *testing.T) {
	repo, _ := newRepo(t)
	hooks := filepath.Join(t.TempDir(), "hooks")
	marker := filepath.Join(t.TempDir(), "hook-ran")
	write(t, filepath.Join(hooks, "post-checkout"), "#!/bin/sh\ntouch "+marker+"\n")
	os.Chmod(filepath.Join(hooks, "post-checkout"), 0o755)
	run(t, repo, "config", "core.hooksPath", hooks)
	root, _ := filepath.EvalSymlinks(t.TempDir())
	m := workspace.NewManager(nil, security.NewPathGuard([]string{repo, root}), gitexec.New(), root)
	if _, _, err := m.CreateWorktree(repo, "hooktest-1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("post-checkout hook ran as hostd")
	}
	// Control: plain git runs it, so the check above is meaningful.
	run(t, repo, "worktree", "add", "-q", "-b", "agent/control", filepath.Join(root, "control"), "HEAD")
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("control: hook did not run under plain git")
	}
}

// A smudge filter the agent configures (here without committing anything: a global-style
// attributes file plus repository config) must not run as hostd when a worktree is created
// or restored. The file is checked out as stored.
func TestWorktreeCheckoutRunsNoSmudgeFilter(t *testing.T) {
	repo, _ := newRepo(t)
	marker := filepath.Join(t.TempDir(), "smudge-ran")
	attrs := filepath.Join(t.TempDir(), "attributes")
	write(t, attrs, "keep.txt filter=pwn\n")
	run(t, repo, "config", "core.attributesFile", attrs)
	run(t, repo, "config", "filter.pwn.smudge", "touch "+marker+"; cat")
	run(t, repo, "config", "filter.pwn.required", "true")
	root, _ := filepath.EvalSymlinks(t.TempDir())
	m := workspace.NewManager(nil, security.NewPathGuard([]string{repo, root}), gitexec.New(), root)
	wt, branch, err := m.CreateWorktree(repo, "smudge-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("smudge filter ran as hostd at worktree add")
	}
	if b, _ := os.ReadFile(filepath.Join(wt, "keep.txt")); string(b) != "one\ntwo\nthree\n" {
		t.Fatalf("keep.txt = %q, want the stored content", b)
	}
	run(t, repo, "-c", "filter.pwn.required=false", "-c", "filter.pwn.clean=cat", "worktree", "remove", wt)
	if err := m.RestoreWorktree(repo, wt, branch, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("smudge filter ran as hostd at worktree restore")
	}
	// Control: plain git runs it, so the checks above are meaningful.
	run(t, repo, "worktree", "add", "-q", "-b", "agent/control", filepath.Join(root, "control"), "HEAD")
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("control: smudge filter did not run under plain git")
	}
}

// submodule.recurse in the repository config must not make worktree creation check out
// (and so run the config of) a submodule.
func TestCreateWorktreeDoesNotRecurseIntoSubmodules(t *testing.T) {
	sub, _ := newRepo(t)
	repo, _ := newRepo(t)
	run(t, repo, "-c", "protocol.file.allow=always", "submodule", "add", "-q", sub, "vendor/sub")
	run(t, repo, "commit", "-q", "-m", "add submodule")
	run(t, repo, "config", "submodule.recurse", "true")
	run(t, repo, "config", "protocol.file.allow", "always")
	root, _ := filepath.EvalSymlinks(t.TempDir())
	m := workspace.NewManager(nil, security.NewPathGuard([]string{repo, root}), gitexec.New(), root)
	wt, _, err := m.CreateWorktree(repo, "submod-1", "")
	if err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(filepath.Join(wt, "vendor", "sub")); len(entries) != 0 {
		t.Fatalf("worktree add checked out the submodule: %d entries", len(entries))
	}
}

// A smudge driver that only applies inside the new worktree (conditional include on the
// task branch or on a linked worktree's git dir) is invisible from the main checkout; it
// must not run either.
func TestWorktreeCheckoutRunsNoConditionalSmudgeFilter(t *testing.T) {
	for _, cond := range []string{"onbranch:agent/**", "gitdir:**/worktrees/**"} {
		repo, _ := newRepo(t)
		marker := filepath.Join(t.TempDir(), "smudge-ran")
		attrs := filepath.Join(t.TempDir(), "attributes")
		write(t, attrs, "keep.txt filter=pwn\n")
		inc := filepath.Join(t.TempDir(), "inc.config")
		write(t, inc, "[filter \"pwn\"]\n\tsmudge = touch "+marker+"; cat\n")
		run(t, repo, "config", "core.attributesFile", attrs)
		run(t, repo, "config", "includeIf."+cond+".path", inc)
		root, _ := filepath.EvalSymlinks(t.TempDir())
		m := workspace.NewManager(nil, security.NewPathGuard([]string{repo, root}), gitexec.New(), root)
		wt, branch, err := m.CreateWorktree(repo, "cond-1", "")
		if err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("%s: smudge filter ran as hostd at worktree add", cond)
		}
		if b, _ := os.ReadFile(filepath.Join(wt, "keep.txt")); string(b) != "one\ntwo\nthree\n" {
			t.Fatalf("%s: keep.txt = %q", cond, b)
		}
		run(t, repo, "worktree", "remove", wt)
		if err := m.RestoreWorktree(repo, wt, branch, ""); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("%s: smudge filter ran as hostd at worktree restore", cond)
		}
		// Control: plain git runs it, so the checks above are meaningful.
		run(t, repo, "worktree", "add", "-q", "-b", "agent/control", filepath.Join(root, "control"), "HEAD")
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("%s: control: smudge filter did not run under plain git", cond)
		}
	}
}
