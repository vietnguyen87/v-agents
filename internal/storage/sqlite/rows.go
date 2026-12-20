package sqlite

import (
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// Rows map onto the tables the migrations create. Each row has the same fields, in the
// same order, as its domain type, so domain.Task(row) and taskRow(t) convert it; the build
// breaks when they drift apart. The json tags are gone: the api package owns the JSON
// contract. TableName pins each table, whatever the Go type is called.

type clientTokenRow struct {
	ID         string `gorm:"primaryKey"`
	Name       string
	TokenHash  string
	CreatedAt  time.Time
	LastUsedAt *time.Time
	RevokedAt  *time.Time
}

func (clientTokenRow) TableName() string { return "client_tokens" }

type repositoryRow struct {
	ID            string `gorm:"primaryKey"`
	Name          string
	Path          string
	DefaultBranch string
	CreatedAt     time.Time
}

func (repositoryRow) TableName() string { return "repositories" }

type taskRow struct {
	ID                string `gorm:"primaryKey"`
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
	Status            domain.TaskStatus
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

	// Stored as a JSON array; "" (tasks recorded before it existed, or none) reads as nil.
	AcceptanceCriteria []string `gorm:"serializer:json;not null"`
}

func (taskRow) TableName() string { return "tasks" }

type agentSessionRow struct {
	ID                string `gorm:"primaryKey"`
	TaskID            string
	Provider          string
	TmuxSession       string
	ProviderSessionID string
	WorkingDir        string
	State             domain.SessionState
	LogPath           string
	CreatedAt         time.Time
	UpdatedAt         time.Time
	EndedAt           *time.Time
}

func (agentSessionRow) TableName() string { return "agent_sessions" }

type eventRow struct {
	Seq        int64 `gorm:"primaryKey;autoIncrement"`
	ID         string
	Type       string
	Source     string
	Severity   string
	TaskID     string
	SessionID  string
	SessionSeq int64
	Message    string
	Payload    string
	CreatedAt  time.Time
}

func (eventRow) TableName() string { return "events" }

type notificationRow struct {
	ID         string `gorm:"primaryKey"`
	EventSeq   int64
	EventID    string
	Type       string
	Source     string
	Severity   string
	TaskID     string
	SessionID  string
	ApprovalID string
	Message    string
	Detail     string // agent's last reply (redacted, capped) for waiting-for-input entries
	Actions    string
	ReadAt     *time.Time
	CreatedAt  time.Time
}

func (notificationRow) TableName() string { return "notifications" }

type approvalRow struct {
	ID           string `gorm:"primaryKey"`
	TaskID       string
	SessionID    string
	Provider     string
	Action       string
	Target       string
	Reason       string
	RiskLevel    string
	ToolInput    string
	InputCut     bool // target stored cut: not reviewable on the phone
	Status       domain.ApprovalStatus
	DecisionNote string
	DecidedAt    *time.Time
	CreatedAt    time.Time
	ExpiresAt    time.Time
	// Derived, not stored (set by the approval manager): Target with invisible characters
	// shown as markers, and whether the whole request fits a one-line Inbox quick approve.
	TargetShown string `gorm:"-"`
	InboxFit    bool   `gorm:"-"`
}

func (approvalRow) TableName() string { return "approval_requests" }

type commandHistoryRow struct {
	ID        int64 `gorm:"primaryKey;autoIncrement"`
	Input     string
	Command   string
	Args      string
	Status    string
	Result    string
	CreatedAt time.Time
}

func (commandHistoryRow) TableName() string { return "command_history" }

type hostMetricRow struct {
	ID             int64   `gorm:"primaryKey;autoIncrement"`
	CPUPercent     float64 `gorm:"column:cpu_percent"`
	MemPercent     float64
	DiskPercent    float64
	Load1          float64 `gorm:"column:load1"`
	ActiveSessions int
	RunningTasks   int
	CreatedAt      time.Time
}

func (hostMetricRow) TableName() string { return "host_metrics" }

type agentUsageRow struct {
	ID                  int64 `gorm:"primaryKey;autoIncrement"`
	TaskID              string
	Provider            string
	SessionID           string
	Model               string
	SourceFile          string
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	CostUSD             *float64 `gorm:"column:cost_usd"`
	Source              string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

func (agentUsageRow) TableName() string { return "agent_usage" }

// pushSubscriptionRow is one device's Web Push subscription. Endpoint is a capability
// URL: it is never returned to clients or logged.
type pushSubscriptionRow struct {
	ID            string `gorm:"primaryKey"`
	TokenID       string
	Endpoint      string
	P256dh        string
	Auth          string
	KeyHash       string
	CreatedAt     time.Time
	LastSuccessAt *time.Time
	LastError     string
	LastErrorAt   *time.Time
}

func (pushSubscriptionRow) TableName() string { return "push_subscriptions" }

type settingRow struct {
	Key       string `gorm:"primaryKey"`
	Value     string
	UpdatedAt time.Time
}

func (settingRow) TableName() string { return "application_settings" }

type auditLogRow struct {
	ID        int64 `gorm:"primaryKey;autoIncrement"`
	Actor     string
	Action    string
	Target    string
	Detail    string
	CreatedAt time.Time
}

func (auditLogRow) TableName() string { return "audit_logs" }

// checkRunRow is one test, build or lint run in a task's work tree, reported by the agent
// (source agent) or run by hostd itself (source hostd).
type checkRunRow struct {
	ID           string `gorm:"primaryKey"`
	TaskID       string
	Source       string
	SessionID    string
	Provider     string
	Ref          string
	Kind         string
	CheckText    string
	Result       string
	ExitCode     *int
	OutputTail   string
	DurationMs   int64
	RecordedHead string
	Fingerprint  string
	ObservedAt   time.Time
	CreatedAt    time.Time
}

func (checkRunRow) TableName() string { return "check_runs" }

var (
	_ = domain.ClientToken(clientTokenRow{})
	_ = domain.Repository(repositoryRow{})
	_ = domain.Task(taskRow{})
	_ = domain.AgentSession(agentSessionRow{})
	_ = domain.Event(eventRow{})
	_ = domain.Notification(notificationRow{})
	_ = domain.ApprovalRequest(approvalRow{})
	_ = domain.CommandHistory(commandHistoryRow{})
	_ = domain.HostMetric(hostMetricRow{})
	_ = domain.AgentUsage(agentUsageRow{})
	_ = domain.PushSubscription(pushSubscriptionRow{})
	_ = domain.ApplicationSetting(settingRow{})
	_ = domain.AuditLog(auditLogRow{})
	_ = domain.CheckRun(checkRunRow{})
)
