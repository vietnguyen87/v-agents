// Package checkexec runs a repository's verify command for hostd: the command named in
// workspace.repositories.<name>.verify, never one from a request. It runs with the user's
// rights and no sandbox, so what it can reach is bounded only by what it inherits: its own
// process group (killed as a whole on timeout, when hostd stops, and after it exits), stdin
// closed, an output cap, and an environment built from a short allowlist instead of hostd's
// own (see docs/security.md).
package checkexec

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"sync"
	"syscall"
	"time"

	"github.com/shirou/gopsutil/v4/process"

	"github.com/vietnguyen87/v-agents/internal/task"
)

const (
	// maxOutput is how much of the end of the command's output is kept.
	maxOutput = 64 << 10
	// waitDelay bounds the wait for the output pipes once the command has exited or been
	// killed: a process that left the group could otherwise hold them open.
	waitDelay = 2 * time.Second
)

// EnvAllowlist names the only variables copied from hostd's environment into the command's.
// Everything else hostd has (an agent's PA_HOOK_TOKEN when hostd itself was started from an
// agent session, TMUX, proxies, cloud credentials) is left out.
var EnvAllowlist = []string{"PATH", "HOME", "USER", "LOGNAME", "SHELL", "TMPDIR", "LANG", "LC_ALL"}

// Env is the command's environment: the allowlisted variables hostd has, nothing else.
func Env() []string {
	var env []string
	for _, k := range EnvAllowlist {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

// Runner implements task.CheckRunner with real processes.
type Runner struct{}

// New returns a Runner.
func New() Runner { return Runner{} }

// Start runs command with /bin/sh -c in dir, in a new process group.
func (Runner) Start(dir, command string, timeout time.Duration) (task.RunningCheck, error) {
	cmd := exec.Command("/bin/sh", "-c", command)
	cmd.Dir = dir
	cmd.Env = Env()
	out := &tailWriter{max: maxOutput}
	cmd.Stdout, cmd.Stderr = out, out // one writer: os/exec calls it from one goroutine at a time
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = waitDelay
	started := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	r := &running{cmd: cmd, out: out, started: started, deadline: started.Add(timeout), done: make(chan struct{}),
		proc: task.CheckProcess{PGID: cmd.Process.Pid, LeaderStart: leaderStart(cmd.Process.Pid)}}
	go func() {
		_ = cmd.Wait() // the exit status is read from cmd.ProcessState
		r.ended = time.Now()
		close(r.done)
	}()
	return r, nil
}

// KillLeftover kills p's process group when its leader is still the process an earlier hostd
// started: same process id and same start time.
func (Runner) KillLeftover(p task.CheckProcess) bool {
	if p.PGID <= 1 || p.LeaderStart == 0 || leaderStart(p.PGID) != p.LeaderStart {
		return false
	}
	return syscall.Kill(-p.PGID, syscall.SIGKILL) == nil
}

// leaderStart is the start time of process pid in Unix milliseconds, 0 when it is gone or
// cannot be read.
func leaderStart(pid int) int64 {
	p, err := process.NewProcess(int32(pid))
	if err != nil {
		return 0
	}
	ms, err := p.CreateTime()
	if err != nil {
		return 0
	}
	return ms
}

type running struct {
	cmd      *exec.Cmd
	out      *tailWriter
	proc     task.CheckProcess
	started  time.Time
	deadline time.Time
	done     chan struct{} // closed once cmd.Wait returned
	ended    time.Time     // set before done closes
}

func (r *running) Process() task.CheckProcess { return r.proc }

func (r *running) Wait(ctx context.Context) task.CheckOutcome {
	timer := time.NewTimer(time.Until(r.deadline))
	defer timer.Stop()
	var o task.CheckOutcome
	select {
	case <-r.done:
	case <-timer.C:
		o.TimedOut = true
	case <-ctx.Done():
		o.Stopped = true
	}
	// Kill the whole group in every case: on a timeout or a stop it ends the run, after a
	// normal exit it ends background processes the command left behind. While a member is
	// left the group id cannot be reused; with none left the kill finds nothing, unless the
	// id was given to a new group leader in that instant (the pid range would have to wrap).
	r.killGroup()
	<-r.done
	o.Duration = r.ended.Sub(r.started)
	o.Output = r.out.String()
	if r.cmd.ProcessState == nil {
		return o // never waited: no status to report
	}
	ws, ok := r.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !ok {
		return o
	}
	switch {
	case ws.Exited():
		// It exited on its own, perhaps while a background child kept the output open
		// past the timeout or the stop: that is its result.
		code := ws.ExitStatus()
		o.ExitCode, o.TimedOut, o.Stopped = &code, false, false
	case ws.Signaled() && !o.TimedOut && !o.Stopped:
		code := 128 + int(ws.Signal())
		o.ExitCode = &code
	}
	return o
}

func (r *running) killGroup() {
	if err := syscall.Kill(-r.proc.PGID, syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
		_ = r.cmd.Process.Kill() // at least the leader
	}
}

// tailWriter keeps the last max bytes written to it, in at most 2*max bytes of memory.
type tailWriter struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (w *tailWriter) Write(p []byte) (int, error) {
	n := len(p)
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(p) > w.max {
		w.buf = w.buf[:0]
		p = p[len(p)-w.max:]
	}
	w.buf = append(w.buf, p...)
	if len(w.buf) > 2*w.max {
		w.buf = append(w.buf[:0], w.buf[len(w.buf)-w.max:]...)
	}
	return n, nil
}

func (w *tailWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.buf[max(0, len(w.buf)-w.max):])
}
