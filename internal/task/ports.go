package task

import (
	"context"

	"personal-ai-workspace/internal/terminal"
)

// Inbox is the part of the notification Inbox that task uses.
type Inbox interface {
	// MarkWaitingInputRead marks the task's unread waiting-for-input entries read.
	MarkWaitingInputRead(ctx context.Context, taskID string) error
}

// SessionRunner runs agents in persistent terminal sessions (tmux in production).
type SessionRunner interface {
	// Start creates a detached session named name running argv in dir.
	Start(name, dir string, argv []string) error
	// PipeTo appends the session's raw output to logPath.
	PipeTo(name, logPath string) error
	// State reports the agent pane; a missing session is Exists=false, not an error.
	State(name string) (terminal.PaneState, error)
	// Capture returns the rendered screen plus up to lines of scrollback (with colours when
	// ansi). A missing session is terminal.ErrNoSession.
	Capture(name string, lines int, ansi bool) (string, error)
	SendText(name, text string) error
	// SendKeys sends named keys; each must pass terminal.ValidKey.
	SendKeys(name string, keys ...string) error
	Resize(name string, cols, rows int) error
	Kill(name string) error
	// List returns the names of the sessions starting with prefix.
	List(prefix string) ([]string, error)
	// AttachCommand is the command a user runs over SSH to join the session.
	AttachCommand(name string) string
}
