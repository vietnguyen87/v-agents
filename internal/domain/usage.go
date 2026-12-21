package domain

import "time"

// AgentUsage is the provider-reported token use and cost of one agent session and model.
// Model is "" for rows whose source named no model (rows stored before models were kept,
// and sessions whose reported cost covers every model).
type AgentUsage struct {
	ID        int64
	TaskID    string
	Provider  string
	SessionID string
	Model     string
	// SourceFile is the transcript or rollout file name whose cumulative counts the row holds
	// ("" for counts of one run). Sessions of a task reading the same file share one usage.
	SourceFile          string
	InputTokens         int64
	OutputTokens        int64
	CacheReadTokens     int64
	CacheCreationTokens int64
	CostUSD             *float64
	Source              string
	CreatedAt           time.Time
	UpdatedAt           time.Time
}

// PlanLimit is one plan-limit window an agent reported for the whole account, such as
// Codex's 5-hour "primary" window: how much is used and when it resets.
type PlanLimit struct {
	Window        string
	UsedPercent   float64
	WindowMinutes int
	ResetsAt      time.Time
	ObservedAt    time.Time
}
