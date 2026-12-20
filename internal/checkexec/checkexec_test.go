package checkexec

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/task"
)

func run(t *testing.T, dir, command string, timeout time.Duration, ctx context.Context) (code *int, out string, timedOut, stopped bool) {
	t.Helper()
	p, err := New().Start(dir, command, timeout)
	if err != nil {
		t.Fatal(err)
	}
	o := p.Wait(ctx)
	return o.ExitCode, o.Output, o.TimedOut, o.Stopped
}

func TestExitStatusAndOutput(t *testing.T) {
	dir := t.TempDir()
	code, out, timedOut, stopped := run(t, dir, `echo to-stdout; echo to-stderr >&2; pwd; exit 3`, time.Minute, context.Background())
	if code == nil || *code != 3 || timedOut || stopped {
		t.Fatalf("code %v timedOut %v stopped %v", code, timedOut, stopped)
	}
	real, _ := filepath.EvalSymlinks(dir)
	for _, want := range []string{"to-stdout", "to-stderr", real} {
		if !strings.Contains(out, want) {
			t.Errorf("output %q lacks %q", out, want)
		}
	}
	if code, _, _, _ := run(t, dir, "true", time.Minute, context.Background()); code == nil || *code != 0 {
		t.Fatalf("true exited %v", code)
	}
	if code, _, _, _ := run(t, dir, "kill -TERM $$", time.Minute, context.Background()); code == nil || *code != 128+int(syscall.SIGTERM) {
		t.Fatalf("a command ended by its own signal: %v, want 128+15", code)
	}
	if _, err := New().Start(filepath.Join(dir, "missing"), "true", time.Minute); err == nil {
		t.Fatal("started in a folder that does not exist")
	}
}

func TestOutputKeepsTheEnd(t *testing.T) {
	_, out, _, _ := run(t, t.TempDir(), `i=0; while [ $i -lt 3000 ]; do echo "line $i ................................................"; i=$((i+1)); done; echo LAST`,
		time.Minute, context.Background())
	if len(out) > maxOutput || !strings.HasSuffix(out, "LAST\n") || strings.Contains(out, "line 0 ") {
		t.Fatalf("kept %d bytes, ends %q", len(out), out[max(0, len(out)-20):])
	}
}

// childGone waits until the process whose id is in file no longer exists.
func childGone(t *testing.T, file string) bool {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
	}
	syscall.Kill(pid, syscall.SIGKILL)
	return false
}

// A background child stays in the command's process group: it must die with the run.
const withChild = `sleep 60 >/dev/null 2>&1 & echo $! > child.pid; `

func TestTimeoutKillsTheProcessGroup(t *testing.T) {
	dir := t.TempDir()
	start := time.Now()
	code, _, timedOut, stopped := run(t, dir, withChild+"sleep 60", time.Second, context.Background())
	if !timedOut || stopped || code != nil {
		t.Fatalf("timedOut %v stopped %v code %v", timedOut, stopped, code)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("timeout took %s", d)
	}
	if !childGone(t, filepath.Join(dir, "child.pid")) {
		t.Fatal("the background child outlived the timeout")
	}
}

func TestStopKillsTheProcessGroup(t *testing.T) {
	dir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(time.Second, cancel)
	code, _, timedOut, stopped := run(t, dir, withChild+"sleep 60", time.Hour, ctx)
	if !stopped || timedOut || code != nil {
		t.Fatalf("stopped %v timedOut %v code %v", stopped, timedOut, code)
	}
	if !childGone(t, filepath.Join(dir, "child.pid")) {
		t.Fatal("the background child outlived hostd stopping the run")
	}
}

func TestExitKillsBackgroundChildren(t *testing.T) {
	dir := t.TempDir()
	code, _, _, _ := run(t, dir, withChild+"exit 0", time.Hour, context.Background())
	if code == nil || *code != 0 {
		t.Fatalf("code %v", code)
	}
	if !childGone(t, filepath.Join(dir, "child.pid")) {
		t.Fatal("a background child outlived the command")
	}
}

// The command's environment is the allowlist: an agent's hook token (present when hostd was
// started from an agent session), a client token or anything else hostd has stays out.
func TestEnvironmentIsTheAllowlist(t *testing.T) {
	secrets := map[string]string{
		"PA_HOOK_TOKEN":      "hook-token-value-1",
		"PA_HOOK_URL":        "http://127.0.0.1:1/hook-url-value",
		"PA_TASK_ID":         "task-id-value-1",
		"HOSTD_CLIENT_TOKEN": "client-token-value-1",
		"TMUX":               "/tmp/tmux-socket-value,1,0",
		"AWS_SECRET_KEY":     "cloud-secret-value-1",
	}
	for k, v := range secrets {
		t.Setenv(k, v)
	}
	t.Setenv("HOME", t.TempDir())
	_, out, _, _ := run(t, t.TempDir(), "env; exit 1", time.Minute, context.Background())
	allowed := append(slices.Clone(EnvAllowlist), "PWD", "SHLVL", "_", "OLDPWD") // the last four the shell sets itself
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		name, _, _ := strings.Cut(line, "=")
		names = append(names, name)
		if !slices.Contains(allowed, name) {
			t.Errorf("variable %s reached the command", name)
		}
	}
	for k, v := range secrets {
		if strings.Contains(out, v) {
			t.Errorf("the value of %s reached the command", k)
		}
	}
	for _, need := range []string{"PATH", "HOME"} {
		if !slices.Contains(names, need) {
			t.Errorf("%s missing: %v", need, names)
		}
	}
}

func TestKillLeftoverChecksTheLeader(t *testing.T) {
	dir := t.TempDir()
	p, err := New().Start(dir, withChild+"sleep 60", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	proc := p.Process()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if raw, _ := os.ReadFile(filepath.Join(dir, "child.pid")); strings.HasSuffix(string(raw), "\n") {
			break // the child runs
		}
	}
	if proc.PGID <= 1 || proc.LeaderStart == 0 {
		t.Fatalf("process %+v", proc)
	}
	r := New()
	for _, wrong := range []struct{ pgid, start int }{{proc.PGID, 0}, {proc.PGID, int(proc.LeaderStart) + 1000}, {0, int(proc.LeaderStart)}} {
		if r.KillLeftover(task.CheckProcess{PGID: wrong.pgid, LeaderStart: int64(wrong.start)}) {
			t.Fatalf("killed with %+v", wrong)
		}
	}
	if err := syscall.Kill(proc.PGID, 0); err != nil {
		t.Fatalf("leader gone after refused kills: %v", err)
	}
	if !r.KillLeftover(proc) {
		t.Fatal("the leftover group was not killed")
	}
	done := make(chan struct{})
	go func() { p.Wait(context.Background()); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the leader survived")
	}
	if !childGone(t, filepath.Join(dir, "child.pid")) {
		t.Fatal("the group's background child survived")
	}
	if r.KillLeftover(proc) {
		t.Fatal("killed a group whose leader is gone")
	}
}

// A command that exited on its own keeps its result even when a background child held its
// output open past the timeout.
func TestExitBeforeTimeoutIsNotATimeout(t *testing.T) {
	dir := t.TempDir()
	code, _, timedOut, stopped := run(t, dir, "sleep 60 & echo $! > child.pid; exit 4", time.Second, context.Background())
	if code == nil || *code != 4 || timedOut || stopped {
		t.Fatalf("code %v timedOut %v stopped %v", code, timedOut, stopped)
	}
	if !childGone(t, filepath.Join(dir, "child.pid")) {
		t.Fatal("the background child outlived the command")
	}
}
