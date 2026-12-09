// Package gitexec runs git processes for the workspace package. The repository belongs to
// the agent, so nothing it configures may run as hostd: every command gets the hardened
// flags below, a timeout and an output cap (see docs/security.md).
package gitexec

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

	"personal-ai-workspace/internal/workspace"
)

const (
	// readTimeout bounds one read-only git call; maxOutput bounds what one call may return.
	readTimeout = 20 * time.Second
	maxOutput   = 64 << 20
	// mutateTimeout bounds one git call that changes worktrees or refs: checking out a
	// large repository into a new worktree takes longer than a read.
	mutateTimeout = 2 * time.Minute
)

// Error is a git command that ran and failed; Code is its exit status.
type Error struct {
	Code int
	Msg  string
}

func (e *Error) Error() string { return e.Msg }

// ExitCode returns git's exit status, or -1 when it is unknown.
func (e *Error) ExitCode() int { return e.Code }

// Runner implements workspace.GitRunner with real git processes.
type Runner struct{}

// New returns a Runner.
func New() Runner { return Runner{} }

// Reader returns a runner for read-only commands in the work tree dir.
func (Runner) Reader(dir string) workspace.Git { return newReader(dir) }

// Mutator returns a runner for commands that change worktrees or refs (worktree
// add/remove/prune, update-ref, fetch): repository hooks are switched off and the call may
// take longer than a read.
func (Runner) Mutator(dir string) workspace.Git {
	r := newReader(dir)
	r.pre = append(r.pre, "-c", "core.hooksPath="+os.DevNull)
	r.timeout = mutateTimeout
	return r
}

// Plain runs git with fixed arguments (never through a shell) and none of the hardening.
func (Runner) Plain(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), errors.New(strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// reader runs git commands in one work tree: no optional index locks, no filesystem
// monitor, pathspecs taken literally, and every configured clean/smudge/process filter
// driver blanked (wherever its attributes come from), so a checkout writes files as
// stored. External diff and textconv programs are disabled per command by the caller.
type reader struct {
	dir     string
	pre     []string
	timeout time.Duration
	env     []string // extra environment for this command (e.g. non-interactive fetch)
}

func newReader(dir string) *reader {
	r := &reader{dir: dir, timeout: readTimeout, pre: []string{"-C", dir, "-c", "core.fsmonitor=false", "-c", "log.showSignature=false",
		"--no-optional-locks", "--literal-pathspecs"}}
	out, _, _ := r.Run(0, "config", "--get-regexp", `^filter\..*\.(clean|smudge|process)$`) // exit 1 = none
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

// Patterned returns a copy that reads pathspecs as patterns: check-ignore refuses
// --literal-pathspecs. Callers pass only paths without pattern characters.
func (r *reader) Patterned() workspace.Git {
	c := *r
	c.pre = slices.DeleteFunc(slices.Clone(r.pre), func(a string) bool { return a == "--literal-pathspecs" })
	return &c
}

// WithEnv returns a copy that adds env to each command's environment.
func (r *reader) WithEnv(env ...string) workspace.Git {
	c := *r
	c.env = append(slices.Clone(r.env), env...)
	return &c
}

// WithConfig returns a copy that passes each "key=value" setting as `-c` to git.
func (r *reader) WithConfig(settings ...string) workspace.Git {
	c := *r
	c.pre = slices.Clone(r.pre)
	for _, kv := range settings {
		c.pre = append(c.pre, "-c", kv)
	}
	return &c
}

// WithTimeout returns a copy whose calls each run for at most d.
func (r *reader) WithTimeout(d time.Duration) workspace.Git {
	c := *r
	c.timeout = d
	return &c
}

// Run executes git and returns at most limit bytes of its output (0: maxOutput, and more
// is an error); over reports that output was dropped. A failed command returns an *Error
// carrying git's exit status.
func (r *reader) Run(limit int, args ...string) (out string, over bool, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), r.timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append(append([]string(nil), r.pre...), args...)...)
	// No lazy fetch of missing objects (partial clones): it would run ssh or credential
	// helpers. WaitDelay stops waiting for a child that keeps the output pipe open.
	cmd.Env = append(append(os.Environ(), "GIT_NO_LAZY_FETCH=1"), r.env...)
	cmd.WaitDelay = 2 * time.Second
	w := &capWriter{max: limit}
	if limit == 0 {
		w.max = maxOutput
	}
	var errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = w, &errb
	err = cmd.Run()
	switch {
	case ctx.Err() != nil:
		return "", false, fmt.Errorf("git %s took longer than %s", args[0], r.timeout)
	case w.over && limit == 0:
		return "", true, fmt.Errorf("git %s returned more than %d MB", args[0], maxOutput>>20)
	case err != nil:
		code := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return w.buf.String(), w.over, &Error{Code: code, Msg: strings.TrimSpace(errb.String())}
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
