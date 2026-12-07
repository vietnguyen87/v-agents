// Package storage defines the persisted records shared by the domain modules.
// The schema itself lives in the migrations package; these structs map onto it.
package storage

import "time"

// TaskStatus is a task lifecycle state. The task manager owns all transitions.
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

type ClientToken struct {
	ID         string     `gorm:"primaryKey" json:"id"`
	Name       string     `json:"name"`
	TokenHash  string     `json:"-"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
	RevokedAt  *time.Time `json:"revoked_at"`
}

type Repository struct {
	ID            string    `gorm:"primaryKey" json:"id"`
	Name          string    `json:"name"`
	Path          string    `json:"path"`
	DefaultBranch string    `json:"default_branch"`
	CreatedAt     time.Time `json:"created_at"`
}

type Task struct {
	ID                string     `gorm:"primaryKey" json:"id"`
	Title             string     `json:"title"`
	Description       string     `json:"description"`
	RepositoryID      string     `json:"repository_id"`
	RepoPath          string     `json:"repo_path"`
	WorkingDir        string     `json:"working_dir"`
	Branch            string     `json:"branch"`
	WorktreePath      string     `json:"worktree_path"`
	WorktreeRemovedAt *time.Time `json:"worktree_removed_at"` // worktree removed by hostd; Resume recreates it
	BaseCommit        string     `json:"base_commit"`         // working tree HEAD at first launch; base of the task's diff
	BaseRef           string     `json:"base_ref"`            // requested start point of a new worktree; "" = configured default
	Provider          string     `json:"provider"`
	Category          string     `json:"category"`
	Mode              string     `json:"mode"`
	Isolation         string     `json:"isolation"`
	Status            TaskStatus `json:"status"`
	StatusReason      string     `json:"status_reason"`
	Progress          *float64   `json:"progress"`
	SessionID         string     `json:"session_id"`
	ProviderSessionID string     `json:"provider_session_id"`
	HookTokenHash     string     `json:"-"`
	Archived          bool       `json:"archived"`
	ExitCode          *int       `json:"exit_code"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
	StartedAt         *time.Time `json:"started_at"`
	FinishedAt        *time.Time `json:"finished_at"`
	LastActivityAt    time.Time  `json:"last_activity_at"`
}

// SessionState is the runtime state of a managed terminal session, independent of
// whether any client is attached to it.
type SessionState string

const (
	SessionActive SessionState = "active" // tmux session exists and the agent pane is alive
	SessionExited SessionState = "exited" // tmux session kept, agent process finished
	SessionEnded  SessionState = "ended"  // tmux session removed
	SessionLost   SessionState = "lost"   // expected session not found during reconciliation
)

type AgentSession struct {
	ID                string       `gorm:"primaryKey" json:"id"`
	TaskID            string       `json:"task_id"`
	Provider          string       `json:"provider"`
	TmuxSession       string       `json:"tmux_session"`
	ProviderSessionID string       `json:"provider_session_id"`
	WorkingDir        string       `json:"working_dir"`
	State             SessionState `json:"state"`
	LogPath           string       `json:"log_path"`
	CreatedAt         time.Time    `json:"created_at"`
	UpdatedAt         time.Time    `json:"updated_at"`
	EndedAt           *time.Time   `json:"ended_at"`
}

type Event struct {
	Seq        int64     `gorm:"primaryKey;autoIncrement" json:"seq"`
	ID         string    `json:"id"`
	Type       string    `json:"type"`
	Source     string    `json:"source"`
	Severity   string    `json:"severity"`
	TaskID     string    `json:"task_id"`
	SessionID  string    `json:"session_id"`
	SessionSeq int64     `json:"session_seq"`
	Message    string    `json:"message"`
	Payload    string    `json:"payload"`
	CreatedAt  time.Time `json:"created_at"`
}

type Notification struct {
	ID         string     `gorm:"primaryKey" json:"id"`
	EventSeq   int64      `json:"event_seq"`
	EventID    string     `json:"event_id"`
	Type       string     `json:"type"`
	Source     string     `json:"source"`
	Severity   string     `json:"severity"`
	TaskID     string     `json:"task_id"`
	SessionID  string     `json:"session_id"`
	ApprovalID string     `json:"approval_id"`
	Message    string     `json:"message"`
	Detail     string     `json:"detail"` // agent's last reply (redacted, capped) for waiting-for-input entries
	Actions    string     `json:"actions"`
	ReadAt     *time.Time `json:"read_at"`
	CreatedAt  time.Time  `json:"created_at"`
}

// ApprovalStatus values. Only "pending" requests accept a decision.
type ApprovalStatus string

const (
	ApprovalPending   ApprovalStatus = "pending"
	ApprovalApproved  ApprovalStatus = "approved"
	ApprovalRejected  ApprovalStatus = "rejected"
	ApprovalExpired   ApprovalStatus = "expired"
	ApprovalCancelled ApprovalStatus = "cancelled"
	// ApprovalAnswered: an agent question answered from the phone, or any request the user
	// answered in the agent's own terminal prompt before the phone did.
	ApprovalAnswered ApprovalStatus = "answered"
)

type ApprovalRequest struct {
	ID           string         `gorm:"primaryKey" json:"id"`
	TaskID       string         `json:"task_id"`
	SessionID    string         `json:"session_id"`
	Provider     string         `json:"provider"`
	Action       string         `json:"action"`
	Target       string         `json:"target"`
	Reason       string         `json:"reason"`
	RiskLevel    string         `json:"risk_level"`
	ToolInput    string         `json:"tool_input"`
	InputCut     bool           `json:"input_cut"` // target stored cut: not reviewable on the phone
	Status       ApprovalStatus `json:"status"`
	DecisionNote string         `json:"decision_note"`
	DecidedAt    *time.Time     `json:"decided_at"`
	CreatedAt    time.Time      `json:"created_at"`
	ExpiresAt    time.Time      `json:"expires_at"`
	// Derived, not stored (set by the approval manager): Target with invisible characters
	// shown as markers, and whether the whole request fits a one-line Inbox quick approve.
	TargetShown string `gorm:"-" json:"target_shown"`
	InboxFit    bool   `gorm:"-" json:"inbox_fit"`
}

func (ApprovalRequest) TableName() string { return "approval_requests" }

type CommandHistory struct {
	ID        int64     `gorm:"primaryKey;autoIncrement" json:"id"`
	Input     string    `json:"input"`
	Command   string    `json:"command"`
	Args      string    `json:"args"`
	Status    string    `json:"status"`
	Result    string    `json:"result"`
	CreatedAt time.Time `json:"created_at"`
}

func (CommandHistory) TableName() string { return "command_history" }

type HostMetric struct {
	ID             int64     `gorm:"primaryKey;autoIncrement" json:"id"`
	CPUPercent     float64   `gorm:"column:cpu_percent" json:"cpu_percent"`
	MemPercent     float64   `json:"mem_percent"`
	DiskPercent    float64   `json:"disk_percent"`
	Load1          float64   `gorm:"column:load1" json:"load1"`
	ActiveSessions int       `json:"active_sessions"`
	RunningTasks   int       `json:"running_tasks"`
	CreatedAt      time.Time `json:"created_at"`
}

type AgentUsage struct {
	ID                  int64     `gorm:"primaryKey;autoIncrement" json:"id"`
	TaskID              string    `json:"task_id"`
	Provider            string    `json:"provider"`
	SessionID           string    `json:"session_id"`
	InputTokens         int64     `json:"input_tokens"`
	OutputTokens        int64     `json:"output_tokens"`
	CacheReadTokens     int64     `json:"cache_read_tokens"`
	CacheCreationTokens int64     `json:"cache_creation_tokens"`
	CostUSD             *float64  `gorm:"column:cost_usd" json:"cost_usd"`
	Source              string    `json:"source"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

func (AgentUsage) TableName() string { return "agent_usage" }

// PushSubscription is one device's Web Push subscription. Endpoint is a capability
// URL: it is never returned to clients or logged.
type PushSubscription struct {
	ID            string     `gorm:"primaryKey" json:"-"`
	TokenID       string     `json:"-"`
	Endpoint      string     `json:"-"`
	P256dh        string     `json:"-"`
	Auth          string     `json:"-"`
	KeyHash       string     `json:"key_hash"`
	CreatedAt     time.Time  `json:"created_at"`
	LastSuccessAt *time.Time `json:"last_success_at"`
	LastError     string     `json:"last_error"`
	LastErrorAt   *time.Time `json:"last_error_at"`
}

type ApplicationSetting struct {
	Key       string    `gorm:"primaryKey" json:"key"`
	Value     string    `json:"value"`
	UpdatedAt time.Time `json:"updated_at"`
}

type AuditLog struct {
	ID        int64     `gorm:"primaryKey;autoIncrement" json:"id"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	Target    string    `json:"target"`
	Detail    string    `json:"detail"`
	CreatedAt time.Time `json:"created_at"`
}

// CheckRun is one test, build or lint command an agent ran, as its hooks or transcript
// reported it. Results are recorded, not verified: the agent could forge them.
type CheckRun struct {
	ID           string    `gorm:"primaryKey" json:"-"`
	TaskID       string    `json:"-"`
	SessionID    string    `json:"session_id"`
	Provider     string    `json:"-"`
	Ref          string    `json:"-"`
	Kind         string    `json:"kind"`
	CheckText    string    `json:"check"`
	Result       string    `json:"result"`
	ExitCode     *int      `json:"exit_code"`
	OutputTail   string    `json:"output_tail,omitempty"`
	DurationMs   int64     `json:"duration_ms"`
	RecordedHead string    `json:"-"`
	Fingerprint  string    `json:"-"`
	ObservedAt   time.Time `json:"observed_at"`
	CreatedAt    time.Time `json:"-"`
}

// Check run results.
const (
	CheckPass        = "pass"
	CheckFail        = "fail"
	CheckUnknown     = "unknown"
	CheckInterrupted = "interrupted"
)
