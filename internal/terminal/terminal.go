// Package terminal holds the rules for agent terminals that do not depend on tmux: the
// launch spec handed to `hostd run-agent`, which keys a client may send, shell quoting
// and cleaning a raw output log. The tmux adapter (internal/session) and the task use
// cases share them.
package terminal

import (
	"encoding/json"
	"errors"
	"os"
	"regexp"
	"strings"
)

// ErrNoSession is returned when the named terminal session does not exist.
var ErrNoSession = errors.New("terminal session not found")

// PaneState describes the agent pane of a session.
type PaneState struct {
	Exists     bool
	Dead       bool
	ExitStatus int
	PID        int
	Attached   int
}

// LaunchSpec is written (mode 0600) by the daemon and read once by `hostd run-agent`
// inside the tmux pane. Passing argv through a file avoids any shell quoting of
// prompts or paths.
type LaunchSpec struct {
	Argv     []string          `json:"argv"`
	Env      map[string]string `json:"env"`
	Dir      string            `json:"dir"`
	Headless bool              `json:"headless"`
	LogPath  string            `json:"log_path"` // headless stdout copy (clean JSON lines)
}

// WriteSpec stores a spec privately.
func WriteSpec(path string, s LaunchSpec) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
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

// ShellQuote single-quotes s for POSIX shells.
func ShellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
