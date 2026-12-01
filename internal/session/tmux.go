// Package session manages persistent terminal sessions on a dedicated tmux server.
// Sessions outlive client connections and daemon restarts; the daemon only observes
// and drives them.
package session

import (
	"bytes"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
)

// SocketName is the dedicated tmux server (-L) used for managed sessions, so the
// user's own tmux server and options are never touched.
const SocketName = "personal-ai-workspace"

// ErrNoSession is returned when the named tmux session does not exist.
var ErrNoSession = errors.New("terminal session not found")

// ErrClientAttached is returned when a resize is refused because a tmux client
// (laptop terminal or SSH) is attached and owns the window size.
var ErrClientAttached = errors.New("another device is attached to this session and sets its size; detach it (Ctrl+B d) to resize here")

// Tmux drives the dedicated tmux server.
type Tmux struct {
	Path         string
	Socket       string
	Width        int
	Height       int
	HistoryLimit int
}

// PaneState describes the agent pane of a session.
type PaneState struct {
	Exists     bool
	Dead       bool
	ExitStatus int
	PID        int
	Attached   int
}

var namePattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// ValidName reports whether name is a safe tmux session name.
func ValidName(name string) bool { return namePattern.MatchString(name) }

// Available reports whether the tmux binary can be executed.
func (t *Tmux) Available() (bool, string) {
	out, err := exec.Command(t.Path, "-V").CombinedOutput()
	if err != nil {
		return false, "tmux not found: install tmux to run managed agent sessions"
	}
	return true, strings.TrimSpace(string(out))
}

func (t *Tmux) run(args ...string) (string, error) {
	full := append([]string{"-L", t.socket()}, args...)
	cmd := exec.Command(t.Path, full...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if strings.Contains(msg, "can't find session") || strings.Contains(msg, "no server running") || strings.Contains(msg, "session not found") || strings.Contains(msg, "error connecting") {
			return "", ErrNoSession
		}
		return "", fmt.Errorf("tmux %s: %s", args[0], msg)
	}
	return out.String(), nil
}

func (t *Tmux) socket() string {
	if t.Socket == "" {
		return SocketName
	}
	return t.Socket
}

// Socket returns the -L socket name clients need to attach.
func (t *Tmux) SocketName() string { return t.socket() }

// Start creates a detached session running argv directly (no shell), in dir.
// Panes remain after the program exits so its last output and exit status stay
// inspectable.
func (t *Tmux) Start(name, dir string, argv []string) error {
	if !ValidName(name) {
		return fmt.Errorf("invalid session name %q", name)
	}
	if len(argv) == 0 {
		return errors.New("empty command")
	}
	for _, a := range argv {
		if a == ";" || strings.HasSuffix(a, `\;`) {
			return errors.New("command arguments may not contain a tmux command separator")
		}
	}
	args := []string{
		"set-option", "-g", "history-limit", strconv.Itoa(t.HistoryLimit), ";",
		"set-option", "-g", "remain-on-exit", "on", ";",
		"new-session", "-d", "-s", name, "-c", dir,
		"-x", strconv.Itoa(t.Width), "-y", strconv.Itoa(t.Height), "--",
	}
	args = append(args, argv...)
	_, err := t.run(args...)
	return err
}

// PipeTo appends everything the pane prints to logPath.
func (t *Tmux) PipeTo(name, logPath string) error {
	_, err := t.run("pipe-pane", "-o", "-t", name, "cat >> "+ShellQuote(logPath))
	return err
}

// State inspects the session's first pane.
func (t *Tmux) State(name string) (PaneState, error) {
	if !ValidName(name) {
		return PaneState{}, fmt.Errorf("invalid session name %q", name)
	}
	// display-message exits 0 with empty output for a missing session, so check
	// existence explicitly first ("=" requests an exact name match).
	if _, err := t.run("has-session", "-t", "="+name); err != nil {
		if errors.Is(err, ErrNoSession) || strings.Contains(err.Error(), "can't find") {
			return PaneState{}, nil
		}
		return PaneState{}, err
	}
	// Fields are '|' separated because pane_dead_status (alive) and pane_pid (dead) are empty.
	out, err := t.run("display-message", "-p", "-t", name+":", "#{pane_dead}|#{pane_dead_status}|#{pane_pid}|#{session_attached}")
	if errors.Is(err, ErrNoSession) {
		return PaneState{}, nil
	}
	if err != nil {
		return PaneState{}, err
	}
	f := strings.Split(strings.TrimSpace(out), "|")
	if len(f) != 4 {
		return PaneState{}, fmt.Errorf("unexpected tmux pane state %q", out)
	}
	st := PaneState{Exists: true, Dead: f[0] == "1"}
	st.ExitStatus, _ = strconv.Atoi(f[1])
	st.PID, _ = strconv.Atoi(f[2])
	st.Attached, _ = strconv.Atoi(f[3])
	return st, nil
}

// Capture returns the pane's visible screen plus up to `lines` of scrollback.
// With ansi, colour escape sequences are kept for client-side rendering.
func (t *Tmux) Capture(name string, lines int, ansi bool) (string, error) {
	if !ValidName(name) {
		return "", fmt.Errorf("invalid session name %q", name)
	}
	if lines < 0 {
		lines = 0
	}
	args := []string{"capture-pane", "-p", "-t", name + ":", "-S", "-" + strconv.Itoa(lines)}
	if ansi {
		args = append(args, "-e")
	}
	return t.run(args...)
}

// allowedKeys are the named keys a client may send.
var allowedKeys = map[string]bool{
	"Enter": true, "Escape": true, "Tab": true, "BTab": true, "BSpace": true, "Space": true,
	"Up": true, "Down": true, "Left": true, "Right": true, "Home": true, "End": true,
	"PageUp": true, "PageDown": true, "DC": true,
}

var ctrlKey = regexp.MustCompile(`^C-[a-z\\\[\]]$`)

// ValidKey reports whether k is a permitted named key (e.g. Enter, C-c, C-b).
func ValidKey(k string) bool { return allowedKeys[k] || ctrlKey.MatchString(k) }

// SendText types literal text into the pane (no key-name interpretation).
func (t *Tmux) SendText(name, text string) error {
	if text == "" {
		return nil
	}
	_, err := t.run("send-keys", "-t", name+":", "-l", "--", text)
	return err
}

// SendKeys sends validated named keys.
func (t *Tmux) SendKeys(name string, keys ...string) error {
	for _, k := range keys {
		if !ValidKey(k) {
			return fmt.Errorf("key %q is not allowed", k)
		}
	}
	if len(keys) == 0 {
		return nil
	}
	args := append([]string{"send-keys", "-t", name + ":"}, keys...)
	_, err := t.run(args...)
	return err
}

// Resize sets the session window size for API clients, which are not tmux clients
// and so cannot size the window themselves. A real attached client (laptop or SSH)
// always owns the size: while one is attached the request is refused. resize-window
// switches the window to window-size "manual", which would pin every later client to
// this size, so the window is set back to "latest" in the same tmux call; with no
// client attached tmux keeps the size until the next client attaches.
func (t *Tmux) Resize(name string, cols, rows int) error {
	if !ValidName(name) {
		return fmt.Errorf("invalid session name %q", name)
	}
	if cols < 20 || cols > 500 || rows < 5 || rows > 300 {
		return errors.New("terminal size out of range")
	}
	st, err := t.State(name)
	if err != nil {
		return err
	}
	if !st.Exists {
		return ErrNoSession
	}
	if st.Attached > 0 {
		return ErrClientAttached
	}
	_, err = t.run(
		"resize-window", "-t", name+":", "-x", strconv.Itoa(cols), "-y", strconv.Itoa(rows), ";",
		"set-window-option", "-t", name+":", "window-size", "latest",
	)
	return err
}

// Kill removes a session and ends its processes.
func (t *Tmux) Kill(name string) error {
	_, err := t.run("kill-session", "-t", name)
	if errors.Is(err, ErrNoSession) {
		return nil
	}
	return err
}

// List returns session names that start with prefix.
func (t *Tmux) List(prefix string) ([]string, error) {
	out, err := t.run("list-sessions", "-F", "#{session_name}")
	if errors.Is(err, ErrNoSession) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, l := range strings.Split(strings.TrimSpace(out), "\n") {
		if l != "" && strings.HasPrefix(l, prefix) {
			names = append(names, l)
		}
	}
	return names, nil
}

// AttachCommand is the command a user runs over SSH to join a session.
func (t *Tmux) AttachCommand(name string) string {
	return fmt.Sprintf("tmux -L %s attach -t %s", t.socket(), name)
}

// ShellQuote single-quotes s for POSIX shells.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
