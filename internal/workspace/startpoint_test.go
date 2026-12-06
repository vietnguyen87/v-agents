package workspace

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-ai-workspace/internal/security"
)

// cloneWithOrigin returns a clone of a fresh bare "origin" (one commit on master), the
// bare repository, and a scratch clone used to push new commits to origin.
func cloneWithOrigin(t *testing.T) (clone, origin, pusher string) {
	t.Helper()
	root, _ := filepath.EvalSymlinks(t.TempDir())
	origin = filepath.Join(root, "origin.git")
	run(t, root, "init", "-q", "--bare", "-b", "master", origin)
	pusher = filepath.Join(root, "pusher")
	run(t, root, "clone", "-q", origin, pusher)
	write(t, filepath.Join(pusher, "a.txt"), "a\n")
	run(t, pusher, "add", "a.txt")
	run(t, pusher, "commit", "-q", "-m", "base")
	run(t, pusher, "push", "-q", "origin", "HEAD:master")
	clone = filepath.Join(root, "clone")
	run(t, root, "clone", "-q", origin, clone)
	return clone, origin, pusher
}

// pushCommit adds a commit to origin's master and returns it.
func pushCommit(t *testing.T, pusher, msg string) string {
	t.Helper()
	run(t, pusher, "commit", "-q", "--allow-empty", "-m", msg)
	run(t, pusher, "push", "-q", "origin", "HEAD:master")
	return run(t, pusher, "rev-parse", "HEAD")
}

func TestCheckRef(t *testing.T) {
	for _, ok := range []string{"origin/master", "feat/x", "v1.2", "abc1234", "HEAD~1"} {
		if err := CheckRef(ok); err != nil {
			t.Errorf("%q refused: %v", ok, err)
		}
	}
	for _, bad := range []string{"", "-x", "--upload-pack=evil", "a b", "a\tb", "a\nb", strings.Repeat("a", MaxRefLength+1)} {
		if CheckRef(bad) == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestStartRef(t *testing.T) {
	clone, _, _ := cloneWithOrigin(t)
	run(t, clone, "remote", "add", "team/fork", "/nowhere")
	remote := map[string][3]string{
		"origin/master":              {"refs/remotes/origin/master", "origin", "master"},
		"remotes/origin/feat/x":      {"refs/remotes/origin/feat/x", "origin", "feat/x"},
		"refs/remotes/origin/master": {"refs/remotes/origin/master", "origin", "master"},
		"team/fork/dev":              {"refs/remotes/team/fork/dev", "team/fork", "dev"}, // the longest remote name wins
	}
	for ref, want := range remote {
		res, r, b, err := StartRef(clone, ref)
		if err != nil || res != want[0] || r != want[1] || b != want[2] {
			t.Errorf("%s: got %q %q %q %v, want %v", ref, res, r, b, err, want)
		}
	}
	for _, ref := range []string{"master", "upstream/master", "origin/", "HEAD", "v1.0"} {
		if res, r, _, err := StartRef(clone, ref); err != nil || r != "" || res != ref {
			t.Errorf("%s: got resolve %q remote %q err %v, want itself, no fetch", ref, res, r, err)
		}
	}
	for _, ref := range []string{"origin/HEAD", "origin/a..b", "origin/a:b", "-x", ""} {
		if _, _, _, err := StartRef(clone, ref); err == nil {
			t.Errorf("%s: accepted", ref)
		}
	}
}

func TestStartRefIsNotShadowedByALocalBranch(t *testing.T) {
	clone, _, pusher := cloneWithOrigin(t)
	stale := run(t, clone, "rev-parse", "HEAD")
	fresh := pushCommit(t, pusher, "upstream")
	run(t, clone, "branch", "origin/master", stale) // a local branch with a remote-looking name
	res, r, b, err := StartRef(clone, "origin/master")
	if err != nil {
		t.Fatal(err)
	}
	if err := FetchRef(clone, r, b); err != nil {
		t.Fatal(err)
	}
	if got, _ := ResolveStart(clone, res); got != fresh {
		t.Fatalf("resolved %s, want the fetched remote-tracking ref %s", got, fresh)
	}
}

func TestFetchRefUpdatesTheRefDespiteANarrowRefspec(t *testing.T) {
	clone, _, pusher := cloneWithOrigin(t)
	run(t, clone, "config", "remote.origin.fetch", "+refs/heads/other:refs/remotes/origin/other")
	fresh := pushCommit(t, pusher, "upstream")
	if err := FetchRef(clone, "origin", "master"); err != nil {
		t.Fatal(err)
	}
	if got, _ := ResolveStart(clone, "refs/remotes/origin/master"); got != fresh {
		t.Fatalf("origin/master stayed at %s, want %s", got, fresh)
	}
}

func TestFetchRefRunsNoProgramTheRepositoryConfigures(t *testing.T) {
	marker := func(t *testing.T) (string, string) {
		dir := t.TempDir()
		m := filepath.Join(dir, "ran")
		script := filepath.Join(dir, "payload.sh")
		os.WriteFile(script, []byte("#!/bin/sh\ntouch "+m+"\nexec git-upload-pack \"$@\"\n"), 0o700)
		return m, script
	}
	ran := func(m string) bool { _, err := os.Lstat(m); return err == nil }

	t.Run("uploadpack", func(t *testing.T) {
		clone, _, pusher := cloneWithOrigin(t)
		m, script := marker(t)
		run(t, clone, "config", "remote.origin.uploadpack", script)
		fresh := pushCommit(t, pusher, "upstream")
		if err := FetchRef(clone, "origin", "master"); err != nil {
			t.Fatal(err)
		}
		if ran(m) {
			t.Fatal("remote.origin.uploadpack ran")
		}
		if got, _ := ResolveStart(clone, "refs/remotes/origin/master"); got != fresh {
			t.Fatal("fetch with the stock upload-pack did not update the ref")
		}
	})
	t.Run("ext transport", func(t *testing.T) {
		clone, _, _ := cloneWithOrigin(t)
		m, script := marker(t)
		run(t, clone, "config", "protocol.ext.allow", "always")
		run(t, clone, "remote", "set-url", "origin", "ext::"+script+" %S")
		if FetchRef(clone, "origin", "master") == nil {
			t.Error("ext:: fetch succeeded")
		}
		if ran(m) {
			t.Fatal("ext:: command ran")
		}
	})
	t.Run("ssh command", func(t *testing.T) {
		clone, _, _ := cloneWithOrigin(t)
		m, _ := marker(t)
		run(t, clone, "config", "core.sshCommand", "touch "+m+" #")
		run(t, clone, "remote", "set-url", "origin", "ssh://127.0.0.1:1/x.git")
		_ = FetchRef(clone, "origin", "master")
		if ran(m) {
			t.Fatal("core.sshCommand ran")
		}
	})
	t.Run("git transport proxy", func(t *testing.T) {
		clone, _, _ := cloneWithOrigin(t)
		m, script := marker(t)
		run(t, clone, "config", "protocol.git.allow", "always")
		run(t, clone, "config", "core.gitProxy", script)
		run(t, clone, "remote", "set-url", "origin", "git://127.0.0.1:1/x.git")
		_ = FetchRef(clone, "origin", "master")
		if ran(m) {
			t.Fatal("core.gitProxy ran")
		}
	})
	t.Run("credential helper", func(t *testing.T) {
		// An HTTPS remote that asks for a password: unhardened, git calls the helper and askpass.
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("WWW-Authenticate", `Basic realm="x"`)
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer srv.Close()
		clone, _, _ := cloneWithOrigin(t)
		m, _ := marker(t)
		run(t, clone, "config", "http.sslVerify", "false")
		run(t, clone, "config", "credential.helper", "!touch "+m+" #")
		run(t, clone, "config", "core.askPass", "touch "+m+" #")
		run(t, clone, "remote", "set-url", "origin", srv.URL+"/x.git")
		if FetchRef(clone, "origin", "master") == nil {
			t.Error("fetch without credentials succeeded")
		}
		if ran(m) {
			t.Fatal("credential helper or askpass ran")
		}
	})
}

func TestFetchRefMovesTheStartPoint(t *testing.T) {
	clone, _, pusher := cloneWithOrigin(t)
	old, _ := ResolveStart(clone, "origin/master")
	fresh := pushCommit(t, pusher, "upstream work")
	if got, _ := ResolveStart(clone, "origin/master"); got != old {
		t.Fatal("origin/master moved without a fetch")
	}
	if err := FetchRef(clone, "origin", "master"); err != nil {
		t.Fatal(err)
	}
	if got, err := ResolveStart(clone, "origin/master"); err != nil || got != fresh {
		t.Fatalf("after fetch: %s %v, want %s", got, err, fresh)
	}
	if when := RefUpdated(clone, "origin/master"); !strings.HasPrefix(when, "last updated ") {
		t.Fatalf("RefUpdated = %q", when)
	}
}

func TestFetchRefFailsFastOnAnUnreachableRemote(t *testing.T) {
	clone, _, _ := cloneWithOrigin(t)
	run(t, clone, "remote", "set-url", "origin", filepath.Join(t.TempDir(), "missing.git"))
	start := time.Now()
	err := FetchRef(clone, "origin", "master")
	if err == nil || err.Error() == "" {
		t.Fatalf("want git's error, got %v", err)
	}
	if strings.Count(err.Error(), "\n") > 2 {
		t.Errorf("error keeps more than three lines: %q", err)
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("fetch took %s", time.Since(start))
	}
	// The local ref is still there to fall back to.
	if _, err := ResolveStart(clone, "origin/master"); err != nil {
		t.Fatal(err)
	}
}

func TestResolveStart(t *testing.T) {
	clone, _, _ := cloneWithOrigin(t)
	head := run(t, clone, "rev-parse", "HEAD")
	run(t, clone, "branch", "feat/local")
	for _, ref := range []string{"origin/master", "feat/local", head, head[:8]} {
		if got, err := ResolveStart(clone, ref); err != nil || got != head {
			t.Errorf("%s: %s %v", ref, got, err)
		}
	}
	for _, ref := range []string{"nope", "origin/nope", "-x", "--all"} {
		if _, err := ResolveStart(clone, ref); err == nil {
			t.Errorf("%s resolved", ref)
		}
	}
}

func TestCreateWorktreeStartsAtTheGivenCommit(t *testing.T) {
	clone, _, pusher := cloneWithOrigin(t)
	upstream := pushCommit(t, pusher, "upstream")
	if err := FetchRef(clone, "origin", "master"); err != nil {
		t.Fatal(err)
	}
	// The main checkout sits on a feature branch with a commit origin does not have.
	run(t, clone, "checkout", "-q", "-b", "feat/mine")
	run(t, clone, "commit", "-q", "--allow-empty", "-m", "local feature")
	wtRoot, _ := filepath.EvalSymlinks(t.TempDir())
	guard := security.NewPathGuard([]string{filepath.Dir(clone), wtRoot})
	m := NewManager(nil, guard, wtRoot)

	start, _ := ResolveStart(clone, "origin/master")
	wt, branch, err := m.CreateWorktree(clone, "start-point-1", start)
	if err != nil {
		t.Fatal(err)
	}
	if got := run(t, wt, "rev-parse", "HEAD"); got != upstream || branch != "agent/start-po" {
		t.Fatalf("worktree at %s on %s, want %s", got, branch, upstream)
	}
	// "" keeps the old behaviour: the main checkout's HEAD.
	wt2, _, err := m.CreateWorktree(clone, "headstart-2", "")
	if err != nil {
		t.Fatal(err)
	}
	if got, want := run(t, wt2, "rev-parse", "HEAD"), run(t, clone, "rev-parse", "HEAD"); got != want {
		t.Fatalf("empty start: %s, want HEAD %s", got, want)
	}
}
