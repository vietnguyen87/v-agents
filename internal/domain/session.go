package domain

import "time"

// SessionState is the runtime state of a managed terminal session, independent of
// whether any client is attached to it.
type SessionState string

const (
	SessionActive SessionState = "active" // tmux session exists and the agent pane is alive
	SessionExited SessionState = "exited" // tmux session kept, agent process finished
	SessionEnded  SessionState = "ended"  // tmux session removed
	SessionLost   SessionState = "lost"   // expected session not found during reconciliation
)

// AgentSession is one agent run in a terminal session.
type AgentSession struct {
	ID                string
	TaskID            string
	Provider          string
	TmuxSession       string
	ProviderSessionID string
	WorkingDir        string
	State             SessionState
	LogPath           string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	EndedAt           *time.Time
}
