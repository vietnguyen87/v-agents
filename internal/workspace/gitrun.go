package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"
)

const (
	// gitTimeout bounds one read-only git call; maxGitOutput bounds what one call may return.
	gitTimeout   = 20 * time.Second
	maxGitOutput = 64 << 20
	// mutateTimeout bounds one git call that changes worktrees or refs: checking out a
	// large repository into a new worktree takes longer than a read.
	mutateTimeout = 2 * time.Minute
)

// GitError is a git command that ran and failed; Code is its exit status.
type GitError struct {
	Code int
	Msg  string
}

func (e *GitError) Error() string { return e.Msg }

// exitCode returns the exit status of a failed git call, or -1 when git did not run to
// completion (timeout, output cap, not started).
func exitCode(err error) int {
	var ge *GitError
	if errors.As(err, &ge) {
		return ge.Code
	}
	return -1
}

// reader runs git commands in one work tree. The repository is the agent's to change, so
// nothing it configures may run as hostd: no optional index locks, no filesystem monitor,
// pathspecs taken literally, and every configured clean/smudge/process filter driver
// blanked (wherever its attributes come from), so a checkout writes files as stored. External diff and textconv programs are disabled
// per command. A mutating reader (newMutator) also runs no repository hooks.
type reader struct {
	dir     string
	pre     []string
	timeout time.Duration
	env     []string // extra environment for this command (e.g. non-interactive fetch)
}

func newReader(dir string) *reader {
	r := &reader{dir: dir, timeout: gitTimeout, pre: []string{"-C", dir, "-c", "core.fsmonitor=false", "-c", "log.showSignature=false",
		"--no-optional-locks", "--literal-pathspecs"}}
	out, _, _ := r.run(0, "config", "--get-regexp", `^filter\..*\.(clean|smudge|process)$`) // exit 1 = none
	for _, line := range strings.Split(out, "\n") {
		key, _, _ := strings.Cut(line, " ")
		if key == "" {
			continue
		}
		// A blanked driver must not be "required", or every diff would fail instead.
		driver := key[:strings.LastIndexByte(key, '.')]
		r.pre = append(r.pre, "-c", key+"=", "-c", driver+".required=false")
	}
	return r
}

// newMutator returns a reader for commands that change worktrees or refs (worktree
// add/remove/prune, update-ref): repository hooks are switched off and the call may take
// longer than a read.
func newMutator(dir string) *reader {
	r := newReader(dir)
	r.pre = append(r.pre, "-c", "core.hooksPath="+os.DevNull)
	r.timeout = mutateTimeout
	return r
}

// addWorktree runs `git worktree add --no-checkout <args>` from repo, then checks the files
// out from inside the new worktree at path. Config can depend on where it is read
// (includeIf onbranch:agent/** or gitdir:**/worktrees/**), so filter drivers are listed and
// blanked where the checkout happens; listing them from repo would miss those.
func addWorktree(repo, path string, args ...string) error {
	if _, err := newMutator(repo).git(append([]string{"worktree", "add", "--no-checkout"}, args...)...); err != nil {
		return fmt.Errorf("git worktree add: %w", err)
	}
	// Like the checkout worktree add does itself: no submodules, whatever submodule.recurse says.
	if _, err := newMutator(path).git("reset", "--hard", "-q", "--no-recurse-submodules", "HEAD"); err != nil {
		return fmt.Errorf("git checkout in the new worktree: %w", err)
	}
	return nil
}

// patterned returns a copy that reads pathspecs as patterns: check-ignore refuses
// --literal-pathspecs. Callers pass only paths without pattern characters.
func (r *reader) patterned() *reader {
	c := *r
	c.pre = slices.DeleteFunc(slices.Clone(r.pre), func(a string) bool { return a == "--literal-pathspecs" })
	return &c
}

// run executes git and returns at most limit bytes of its output (0: maxGitOutput, and
// more is an error); over reports that output was dropped. A failed command returns a
// *GitError carrying git's exit status.
func (r *reader) run(limit int, args ...string) (out string, over bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append(append([]string(nil), r.pre...), args...)...)
	// No lazy fetch of missing objects (partial clones): it would run ssh or credential
	// helpers. WaitDelay stops waiting for a child that keeps the output pipe open.
	cmd.Env = append(append(os.Environ(), "GIT_NO_LAZY_FETCH=1"), r.env...)
	cmd.WaitDelay = 2 * time.Second
	w := &capWriter{max: limit}
	if limit == 0 {
		w.max = maxGitOutput
	}
	var errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = w, &errb
	err = cmd.Run()
	switch {
	case ctx.Err() != nil:
		return "", false, fmt.Errorf("git %s took longer than %s", args[0], r.timeout)
	case w.over && limit == 0:
		return "", true, fmt.Errorf("git %s returned more than %d MB", args[0], maxGitOutput>>20)
	case err != nil:
		code := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return w.buf.String(), w.over, &GitError{Code: code, Msg: strings.TrimSpace(errb.String())}
	}
	return w.buf.String(), w.over, nil
}

// capWriter keeps the first max bytes and drops the rest, so git can finish.
type capWriter struct {
	buf  bytes.Buffer
	max  int
	over bool
}

func (w *capWriter) Write(p []byte) (int, error) {
	if room := w.max - w.buf.Len(); room < len(p) {
		w.over = true
		if room > 0 {
			w.buf.Write(p[:room])
		}
		return len(p), nil
	}
	return w.buf.Write(p)
}

func (r *reader) git(args ...string) (string, error) {
	out, _, err := r.run(0, args...)
	return out, err
}
