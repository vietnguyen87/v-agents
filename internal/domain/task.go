package domain

import (
	"fmt"
	"strings"
	"time"
)

// TaskStatus is a task lifecycle state. The task use cases own all transitions.
type TaskStatus string

const (
	StatusCreated            TaskStatus = "CREATED"
	StatusQueued             TaskStatus = "QUEUED"
	StatusRunning            TaskStatus = "RUNNING"
	StatusWaitingForInput    TaskStatus = "WAITING_FOR_INPUT"
	StatusWaitingForApproval TaskStatus = "WAITING_FOR_APPROVAL"
	StatusCompleted          TaskStatus = "COMPLETED"
	StatusFailed             TaskStatus = "FAILED"
	StatusCancelled          TaskStatus = "CANCELLED"
)

// Terminal reports whether no agent process is expected to be running.
func (s TaskStatus) Terminal() bool {
	return s == StatusCompleted || s == StatusFailed || s == StatusCancelled
}

// Active reports whether the task currently occupies an execution slot.
func (s TaskStatus) Active() bool {
	return s == StatusRunning || s == StatusWaitingForInput || s == StatusWaitingForApproval
}

// transitions is the lifecycle state machine. Resume re-enters RUNNING from a finished
// state.
var transitions = map[TaskStatus][]TaskStatus{
	StatusCreated:            {StatusQueued, StatusRunning, StatusCancelled, StatusFailed},
	StatusQueued:             {StatusRunning, StatusCancelled, StatusFailed},
	StatusRunning:            {StatusWaitingForInput, StatusWaitingForApproval, StatusCompleted, StatusFailed, StatusCancelled},
	StatusWaitingForInput:    {StatusRunning, StatusWaitingForApproval, StatusCompleted, StatusFailed, StatusCancelled},
	StatusWaitingForApproval: {StatusRunning, StatusWaitingForInput, StatusCompleted, StatusFailed, StatusCancelled},
	StatusCompleted:          {StatusRunning},
	StatusFailed:             {StatusRunning},
	StatusCancelled:          {StatusRunning},
}

// CanTransition reports whether from -> to is a legal lifecycle step.
func CanTransition(from, to TaskStatus) bool {
	for _, s := range transitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

// Task is a unit of agent work.
type Task struct {
	ID                string
	Title             string
	Description       string
	RepositoryID      string
	RepoPath          string
	WorkingDir        string
	Branch            string
	WorktreePath      string
	WorktreeRemovedAt *time.Time // worktree removed by hostd; Resume recreates it
	BaseCommit        string     // working tree HEAD at first launch; base of the task's diff
	BaseRef           string     // requested start point of a new worktree; "" = configured default
	Provider          string
	Category          string
	Mode              string
	Isolation         string
	Model             string // model the agent runs; "" = the agent's default
	Effort            string // reasoning effort; "" = the agent's default
	Status            TaskStatus
	StatusReason      string
	Progress          *float64
	SessionID         string
	ProviderSessionID string
	HookTokenHash     string
	Archived          bool
	ExitCode          *int
	CreatedAt         time.Time
	UpdatedAt         time.Time
	StartedAt         *time.Time
	FinishedAt        *time.Time
	LastActivityAt    time.Time

	// AcceptanceCriteria are what "done" means, fixed at creation and sent in the prompt
	// of every new session. Each is one line of at most 300 characters; nil = none.
	AcceptanceCriteria []string
}

// Transition is a validated status change of a task, ready to be stored.
type Transition struct {
	From, To TaskStatus
	Reason   string
	At       time.Time  // becomes updated_at and last_activity_at
	Finished *time.Time // set when To is terminal: becomes finished_at
}

// TransitionTo validates a move to status to at time now. Staying in the same status is
// allowed (the reason and times are refreshed). The task itself is not changed.
func (t Task) TransitionTo(to TaskStatus, reason string, now time.Time) (Transition, error) {
	if t.Status != to && !CanTransition(t.Status, to) {
		return Transition{}, fmt.Errorf("%w: %s -> %s", ErrInvalidState, t.Status, to)
	}
	tr := Transition{From: t.Status, To: to, Reason: reason, At: now}
	if to.Terminal() {
		tr.Finished = &now
	}
	return tr, nil
}

// Repository is a registered git repository tasks can run in.
type Repository struct {
	ID            string
	Name          string
	Path          string
	DefaultBranch string
	CreatedAt     time.Time
}

// Action is a button the phone shows, with its label: hostd decides which apply.
type Action struct {
	ID    string `json:"id"` // open_task | open_terminal | approve | reject | complete | start | …
	Label string `json:"label"`
	// Disabled: shown but not usable now (a task sheet's verify button while a run is in progress).
	Disabled bool `json:"disabled,omitempty"`
}

// RepoName is where a task works, for people: its registered repository's name, else the
// folder name of its repository path or working directory, else "".
func RepoName(t Task, repos []Repository) string {
	if t.RepositoryID != "" {
		for _, r := range repos {
			if r.ID == t.RepositoryID && r.Name != "" {
				return r.Name
			}
		}
	}
	p := t.RepoPath
	if p == "" {
		p = t.WorkingDir
	}
	p = strings.TrimRight(p, "/")
	return p[strings.LastIndex(p, "/")+1:]
}
