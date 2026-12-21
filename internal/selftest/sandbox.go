// Package selftest runs the daemon in a throwaway sandbox (temporary data dir,
// private tmux server, mock agent) and drives it through its public API exactly as
// a client would. It backs `hostd --self-test`, `hostd --screenshot` and
// `hostd --sandbox-serve` (the browser suite's server).
package selftest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"github.com/vietnguyen87/v-agents/internal/api"
	"github.com/vietnguyen87/v-agents/internal/app"
	"github.com/vietnguyen87/v-agents/internal/config"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

// Sandbox is a fully isolated running daemon.
type Sandbox struct {
	Dir     string
	Repo    string
	Base    string
	Token   string
	App     *app.App
	cfgPath string
	opt     app.Options
	cancel  context.CancelFunc
	done    chan error
	http    *http.Client
	socket  string
}

// Options tune a sandbox for special checks.
type Options struct {
	// ClaudePermissionMode is passed to Claude Code (empty keeps the user's own setting).
	ClaudePermissionMode string
	// CodexApprovalPolicy is passed to Codex as approval_policy (empty keeps the user's own setting).
	CodexApprovalPolicy string
}

// NewSandbox prepares a temp workspace with a git repository and starts hostd.
func NewSandbox(exe, version string, web fs.FS) (*Sandbox, error) {
	return NewSandboxWith(exe, version, web, Options{})
}

// NewSandboxWith is NewSandbox with options.
func NewSandboxWith(exe, version string, web fs.FS, o Options) (*Sandbox, error) {
	dir, err := os.MkdirTemp("", "hostd-sandbox-")
	if err != nil {
		return nil, err
	}
	dir, _ = filepath.EvalSymlinks(dir)
	s := &Sandbox{Dir: dir, Repo: filepath.Join(dir, "repos", "demo-service"), http: &http.Client{Timeout: 30 * time.Second},
		socket: fmt.Sprintf("pa-selftest-%d-%d", os.Getpid(), time.Now().UnixNano()%100000),
		opt:    app.Options{HostdPath: exe, Version: version, WebFS: web}}
	if err := s.initRepo(); err != nil {
		s.Close()
		return nil, err
	}
	port, err := freePort()
	if err != nil {
		s.Close()
		return nil, err
	}
	cfg := fmt.Sprintf(`server:
  bind_address: 127.0.0.1
  port: %d
storage:
  data_dir: %q
workspace:
  allowed_repository_paths: [%q]
  repositories:
    demo-service:
      verify:
        command: %q
        timeout_seconds: 60
agents:
  default_provider: mock
  enable_mock_provider: true
  max_concurrent_tasks: 4
  plan_limit_refresh_minutes: 0
  usage_from_all_sessions: false
  claude_permission_mode: %q
  codex_approval_policy: %q
tmux:
  socket_name: %q
  session_prefix: "pa-"
approvals:
  timeout_seconds: 30
resources:
  sample_interval_seconds: 2
events:
  heartbeat_interval_seconds: 2
logging:
  level: warn
power:
  keep_awake: false
`, port, filepath.Join(dir, "data"), filepath.Join(dir, "repos"), sandboxVerifyCommand, o.ClaudePermissionMode, o.CodexApprovalPolicy, s.socket)
	s.cfgPath = filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(s.cfgPath, []byte(cfg), 0o600); err != nil {
		s.Close()
		return nil, err
	}
	s.Base = fmt.Sprintf("http://127.0.0.1:%d", port)
	if err := s.start(); err != nil {
		s.Close()
		return nil, err
	}
	path, _, err := s.App.EnsureBootstrapToken()
	if err != nil {
		s.Close()
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		s.Close()
		return nil, err
	}
	s.Token = strings.TrimSpace(string(raw))
	return s, nil
}

func (s *Sandbox) initRepo() error {
	return initRepoWithOrigin(s.Repo, filepath.Join(s.Dir, "remotes", "demo-service.git"))
}

// initRepoWithOrigin makes repo with one commit on master, pushed to a fresh bare
// repository at origin, like a clone of a real project: tasks that start a worktree from
// origin/master then find it.
func initRepoWithOrigin(repo, origin string) error {
	if err := os.MkdirAll(repo, 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# "+filepath.Base(repo)+"\n"), 0o600); err != nil {
		return err
	}
	if _, err := gitIn(filepath.Dir(origin), "init", "-q", "--bare", "-b", "master", origin); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"init", "-q", "-b", "master"},
		{"add", "README.md"},
		{"commit", "-q", "-m", "init"},
		{"remote", "add", "origin", origin},
		{"push", "-q", "-u", "origin", "master"},
	} {
		if _, err := gitIn(repo, args...); err != nil {
			return err
		}
	}
	return nil
}

// gitIn runs git in dir with a fixed identity and returns its trimmed output.
func gitIn(dir string, args ...string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=selftest", "-c", "user.email=selftest@localhost"}, args...)...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %v: %v %s", args, err, out)
	}
	return strings.TrimSpace(string(out)), nil
}

func (s *Sandbox) start() error {
	cfg, err := config.Load(s.cfgPath)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := app.New(cfg, log, s.opt)
	if err != nil {
		return err
	}
	s.App = a
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel
	s.done = make(chan error, 1)
	go func() { s.done <- a.Serve(ctx) }()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if resp, err := http.Get(s.Base + "/health"); err == nil {
			resp.Body.Close()
			return nil
		}
		select {
		case err := <-s.done:
			return fmt.Errorf("daemon exited during startup: %v", err)
		case <-time.After(100 * time.Millisecond):
		}
	}
	return errors.New("daemon did not become healthy")
}

func (s *Sandbox) stop() {
	if s.cancel != nil {
		s.cancel()
		select {
		case <-s.done:
		case <-time.After(10 * time.Second):
		}
		s.cancel = nil
	}
	if s.App != nil {
		s.App.Close()
		s.App = nil
	}
}

// Restart stops the daemon (agent sessions keep running in tmux) and starts it again.
func (s *Sandbox) Restart() error {
	s.stop()
	return s.start()
}

// Close stops everything, kills the private tmux server and deletes the sandbox.
func (s *Sandbox) Close() {
	s.stop()
	exec.Command("tmux", "-L", s.socket, "kill-server").Run()
	// kill-server leaves the socket file behind (tmux 3.8), outside the sandbox dir.
	os.Remove(tmuxSocketPath(s.socket))
	os.RemoveAll(s.Dir)
}

// tmuxSocketPath is where `tmux -L name` puts its socket: $TMUX_TMPDIR (default /tmp),
// then tmux-<uid>/name.
func tmuxSocketPath(name string) string {
	dir := os.Getenv("TMUX_TMPDIR")
	if dir == "" {
		dir = "/tmp"
	}
	return filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), name)
}

// KillTmuxSession removes one session behind the daemon's back (failure injection).
func (s *Sandbox) KillTmuxSession(name string) error {
	return exec.Command("tmux", "-L", s.socket, "kill-session", "-t", name).Run()
}

// Do performs an API call. token "" sends no Authorization header.
func (s *Sandbox) Do(method, path, token string, body, out any) (int, error) {
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, s.Base+path, rd)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := s.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if out != nil && len(raw) > 0 {
		_ = json.Unmarshal(raw, out)
	}
	if resp.StatusCode >= 400 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &e)
		return resp.StatusCode, fmt.Errorf("%s %s: %d %s", method, path, resp.StatusCode, e.Error)
	}
	return resp.StatusCode, nil
}

// API is Do with the sandbox token.
func (s *Sandbox) API(method, path string, body, out any) (int, error) {
	return s.Do(method, path, s.Token, body, out)
}

// CreateTask creates and starts a mock task with a scenario.
func (s *Sandbox) CreateTask(title, category, mode, scenario string) (api.TaskDTO, error) {
	return s.CreateTaskFor("mock", title, "scenario:"+scenario, category, mode)
}

// CreateTaskFor creates and starts a task for any registered provider in the sandbox repo.
// It asks for isolation "auto" (the first task works in the main checkout, a concurrent
// one gets a worktree), which these steps were written to check; the configured default
// isolation is checked by the start_point step.
func (s *Sandbox) CreateTaskFor(provider, title, description, category, mode string) (api.TaskDTO, error) {
	var t api.TaskDTO
	_, err := s.API("POST", "/api/v1/tasks", map[string]any{
		"title": title, "description": description, "provider": provider, "category": category,
		"mode": mode, "working_dir": s.Repo, "isolation": "auto", "start": true,
	}, &t)
	return t, err
}

// WaitStatus polls a task until it reaches one of the wanted statuses.
func (s *Sandbox) WaitStatus(id string, timeout time.Duration, want ...domain.TaskStatus) (api.TaskDTO, error) {
	deadline := time.Now().Add(timeout)
	var t api.TaskDTO
	for time.Now().Before(deadline) {
		var d struct {
			Task api.TaskDTO `json:"task"`
		}
		if _, err := s.API("GET", "/api/v1/tasks/"+id, nil, &d); err == nil {
			t = d.Task
			for _, w := range want {
				if t.Status == w {
					return t, nil
				}
			}
		}
		time.Sleep(150 * time.Millisecond)
	}
	return t, fmt.Errorf("task %s stayed %s (wanted %v) — %s", id[:8], t.Status, want, t.StatusReason)
}

// StreamEvents connects to the WebSocket from cursor `since` and collects events
// for the given duration.
func (s *Sandbox) StreamEvents(since int64, d time.Duration) (hello map[string]any, events []api.EventDTO, err error) {
	url := strings.Replace(s.Base, "http", "ws", 1) + "/api/v1/events/stream"
	conn, _, err := websocket.DefaultDialer.Dial(url, nil)
	if err != nil {
		return nil, nil, err
	}
	defer conn.Close()
	if err := conn.WriteJSON(map[string]any{"type": "auth", "token": s.Token, "since": since}); err != nil {
		return nil, nil, err
	}
	conn.SetReadDeadline(time.Now().Add(d))
	for {
		var m struct {
			Type  string        `json:"type"`
			Event *api.EventDTO `json:"event"`
			Error string        `json:"error"`
		}
		if err := conn.ReadJSON(&m); err != nil {
			break
		}
		switch m.Type {
		case "hello":
			hello = map[string]any{"type": "hello"}
		case "error":
			return nil, nil, errors.New(m.Error)
		case "event":
			events = append(events, *m.Event)
			conn.WriteJSON(map[string]any{"type": "ack", "seq": m.Event.Seq})
		}
	}
	if hello == nil {
		return nil, nil, errors.New("no hello frame received")
	}
	return hello, events, nil
}

func freePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}
