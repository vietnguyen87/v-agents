package api

import (
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/task"
)

// DTOs are the JSON contract of the REST API and the event stream. They are separate from
// the domain types so the stored schema, the business rules and what the phone reads can
// change independently. testdata/golden locks their shape.

// TaskDTO is the JSON shape of a task (also decoded by the self-test and e2e clients).
type TaskDTO struct {
	ID                string            `json:"id"`
	Title             string            `json:"title"`
	Description       string            `json:"description"`
	RepositoryID      string            `json:"repository_id"`
	RepoPath          string            `json:"repo_path"`
	WorkingDir        string            `json:"working_dir"`
	Branch            string            `json:"branch"`
	WorktreePath      string            `json:"worktree_path"`
	WorktreeRemovedAt *time.Time        `json:"worktree_removed_at"`
	BaseCommit        string            `json:"base_commit"`
	BaseRef           string            `json:"base_ref"`
	Provider          string            `json:"provider"`
	Category          string            `json:"category"`
	Mode              string            `json:"mode"`
	Isolation         string            `json:"isolation"`
	Model             string            `json:"model"`  // "" = the agent's default
	Effort            string            `json:"effort"` // "" = the agent's default
	Status            domain.TaskStatus `json:"status"`
	StatusReason      string            `json:"status_reason"`
	Progress          *float64          `json:"progress"`
	SessionID         string            `json:"session_id"`
	ProviderSessionID string            `json:"provider_session_id"`
	Archived          bool              `json:"archived"`
	ExitCode          *int              `json:"exit_code"`
	CreatedAt         time.Time         `json:"created_at"`
	UpdatedAt         time.Time         `json:"updated_at"`
	StartedAt         *time.Time        `json:"started_at"`
	FinishedAt        *time.Time        `json:"finished_at"`
	LastActivityAt    time.Time         `json:"last_activity_at"`
	// WorktreeLive: the task has a worktree hostd has not removed.
	WorktreeLive bool `json:"worktree_live"`

	// Always an array: [] when the task has none.
	AcceptanceCriteria []string `json:"acceptance_criteria"`

	// RepoName is where the task works, for people (domain.RepoName). Set on the task list
	// and the task detail, which know the registered repositories.
	RepoName string `json:"repo_name,omitempty"`
}

// toTaskDTO leaves out the hook token hash.
func toTaskDTO(t domain.Task) TaskDTO {
	return TaskDTO{
		ID: t.ID, Title: t.Title, Description: t.Description, RepositoryID: t.RepositoryID, RepoPath: t.RepoPath,
		WorkingDir: t.WorkingDir, Branch: t.Branch, WorktreePath: t.WorktreePath, WorktreeRemovedAt: t.WorktreeRemovedAt,
		BaseCommit: t.BaseCommit, BaseRef: t.BaseRef, Provider: t.Provider, Category: t.Category, Mode: t.Mode,
		Isolation: t.Isolation, Model: t.Model, Effort: t.Effort, Status: t.Status, StatusReason: t.StatusReason, Progress: t.Progress,
		SessionID: t.SessionID, ProviderSessionID: t.ProviderSessionID, Archived: t.Archived, ExitCode: t.ExitCode,
		CreatedAt: t.CreatedAt, UpdatedAt: t.UpdatedAt, StartedAt: t.StartedAt, FinishedAt: t.FinishedAt,
		LastActivityAt: t.LastActivityAt, WorktreeLive: worktreeLive(t), AcceptanceCriteria: nonNilStrings(t.AcceptanceCriteria),
	}
}

// worktreeLive: the task has a worktree hostd has not removed.
func worktreeLive(t domain.Task) bool { return t.WorktreePath != "" && t.WorktreeRemovedAt == nil }

// toTaskDTONamed is toTaskDTO with the task's repository name.
func toTaskDTONamed(t domain.Task, repos []domain.Repository) TaskDTO {
	d := toTaskDTO(t)
	d.RepoName = domain.RepoName(t, repos)
	return d
}

// taskResultDTO is a task after an archive or worktree removal, with what happened to
// its worktree.
type taskResultDTO struct {
	TaskDTO
	Worktree *task.WorktreeOutcome `json:"worktree,omitempty"`
}

func toTaskResultDTO(r task.TaskResult) taskResultDTO {
	return taskResultDTO{TaskDTO: toTaskDTO(r.Task), Worktree: r.Worktree}
}

type repositoryDTO struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Path          string    `json:"path"`
	DefaultBranch string    `json:"default_branch"`
	CreatedAt     time.Time `json:"created_at"`
}

func toRepositoryDTO(r domain.Repository) repositoryDTO {
	return repositoryDTO{ID: r.ID, Name: r.Name, Path: r.Path, DefaultBranch: r.DefaultBranch, CreatedAt: r.CreatedAt}
}

type agentSessionDTO struct {
	ID                string              `json:"id"`
	TaskID            string              `json:"task_id"`
	Provider          string              `json:"provider"`
	TmuxSession       string              `json:"tmux_session"`
	ProviderSessionID string              `json:"provider_session_id"`
	WorkingDir        string              `json:"working_dir"`
	State             domain.SessionState `json:"state"`
	LogPath           string              `json:"log_path"`
	CreatedAt         time.Time           `json:"created_at"`
	UpdatedAt         time.Time           `json:"updated_at"`
	EndedAt           *time.Time          `json:"ended_at"`
}

func toAgentSessionDTO(s domain.AgentSession) agentSessionDTO {
	return agentSessionDTO{
		ID: s.ID, TaskID: s.TaskID, Provider: s.Provider, TmuxSession: s.TmuxSession,
		ProviderSessionID: s.ProviderSessionID, WorkingDir: s.WorkingDir, State: s.State, LogPath: s.LogPath,
		CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt, EndedAt: s.EndedAt,
	}
}

// sessionTaskRef is the part of a session's task the Terminal header and picker show.
type sessionTaskRef struct {
	Title    string            `json:"title"`
	Status   domain.TaskStatus `json:"status"`
	Archived bool              `json:"archived"`
	RepoName string            `json:"repo_name"`
}

// sessionWithTaskDTO is a session with its task (GET /sessions?with_task=1); Task is absent
// when the task is gone.
type sessionWithTaskDTO struct {
	agentSessionDTO
	Task *sessionTaskRef `json:"task,omitempty"`
}

// sessionStatusDTO is a stored session with what tmux reports about it now.
type sessionStatusDTO struct {
	agentSessionDTO
	Alive         bool   `json:"alive"`
	Exists        bool   `json:"exists"`
	Attached      int    `json:"attached_clients"`
	AttachCommand string `json:"attach_command"`
}

func toSessionStatusDTO(s task.SessionStatus) sessionStatusDTO {
	return sessionStatusDTO{agentSessionDTO: toAgentSessionDTO(s.AgentSession),
		Alive: s.Alive, Exists: s.Exists, Attached: s.Attached, AttachCommand: s.AttachCommand}
}

// checkRunDTO is a recorded check run as GET /tasks/{id}/checks shows it: no task id,
// provider item ref, fingerprint, recorded head or provider.
type checkRunDTO struct {
	Source     string    `json:"source"` // agent (reported by the agent) | hostd (run by hostd)
	SessionID  string    `json:"session_id"`
	Kind       string    `json:"kind"`
	CheckText  string    `json:"check"`
	Result     string    `json:"result"`
	ExitCode   *int      `json:"exit_code"`
	OutputTail string    `json:"output_tail,omitempty"`
	DurationMs int64     `json:"duration_ms"`
	ObservedAt time.Time `json:"observed_at"`
	Stale      *bool     `json:"stale"` // nil: unknown whether the code changed since the run
}

type checkListDTO struct {
	SessionID   string           `json:"session_id"`
	SessionLive bool             `json:"session_live"`
	Checks      []checkRunDTO    `json:"checks"`
	Verify      *verifyStatusDTO `json:"verify"` // null: the task's repository has no verify command
}

// verifyStatusDTO is the verify command POST /tasks/{id}/verify runs for the task.
type verifyStatusDTO struct {
	CheckText string `json:"check"`
	Running   bool   `json:"running"`
}

func toCheckListDTO(l task.CheckList) checkListDTO {
	out := checkListDTO{SessionID: l.SessionID, SessionLive: l.SessionLive, Checks: mapAll(l.Checks, func(c task.CheckResult) checkRunDTO {
		return checkRunDTO{Source: c.Source, SessionID: c.SessionID, Kind: c.Kind, CheckText: c.CheckText, Result: c.Result, ExitCode: c.ExitCode,
			OutputTail: c.OutputTail, DurationMs: c.DurationMs, ObservedAt: c.ObservedAt, Stale: c.Stale}
	})}
	if l.Verify != nil {
		out.Verify = &verifyStatusDTO{CheckText: l.Verify.CheckText, Running: l.Verify.Running}
	}
	return out
}

// verifyRunDTO is the run POST /tasks/{id}/verify started; its result arrives as a
// check.recorded event and in GET /tasks/{id}/checks.
type verifyRunDTO struct {
	ID             string    `json:"id"`
	TaskID         string    `json:"task_id"`
	Source         string    `json:"source"`
	Kind           string    `json:"kind"`
	CheckText      string    `json:"check"`
	TimeoutSeconds int64     `json:"timeout_seconds"`
	StartedAt      time.Time `json:"started_at"`
}

func toVerifyRunDTO(r task.VerifyRun) verifyRunDTO {
	return verifyRunDTO{ID: r.ID, TaskID: r.TaskID, Source: domain.CheckSourceHostd, Kind: r.Kind, CheckText: r.CheckText,
		TimeoutSeconds: int64(r.Timeout / time.Second), StartedAt: r.StartedAt}
}

// commandDataDTO maps the domain values that commands return in Result.Data to their
// JSON contract; other values are already shaped for JSON.
func commandDataDTO(v any) any {
	switch d := v.(type) {
	case domain.Task:
		return toTaskDTO(d)
	case []domain.Task:
		return mapAll(d, toTaskDTO)
	case task.SessionStatus:
		return toSessionStatusDTO(d)
	}
	return v
}

// EventDTO is the JSON shape of an event (also decoded by the self-test and e2e clients).
type EventDTO struct {
	Seq        int64     `json:"seq"`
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

func toEventDTO(e domain.Event) EventDTO {
	return EventDTO{
		Seq: e.Seq, ID: e.ID, Type: e.Type, Source: e.Source, Severity: e.Severity, TaskID: e.TaskID,
		SessionID: e.SessionID, SessionSeq: e.SessionSeq, Message: e.Message, Payload: eventPayload(e), CreatedAt: e.CreatedAt,
	}
}

// eventPayload masks the agent's reply carried by a waiting-for-input event (replayed over
// /events and the WebSocket), like the same text in the Inbox. Other payloads are as stored.
func eventPayload(e domain.Event) string {
	if e.Type == event.AgentWaitingInput {
		return security.Redact(e.Payload)
	}
	return e.Payload
}

// NotificationDTO is the JSON shape of an Inbox entry (also decoded by the self-test and e2e clients).
type NotificationDTO struct {
	ID         string     `json:"id"`
	EventSeq   int64      `json:"event_seq"`
	EventID    string     `json:"event_id"`
	Type       string     `json:"type"`
	Source     string     `json:"source"`
	Severity   string     `json:"severity"`
	TaskID     string     `json:"task_id"`
	SessionID  string     `json:"session_id"`
	ApprovalID string     `json:"approval_id"`
	Message    string     `json:"message"`
	Detail     string     `json:"detail"`
	Actions    string     `json:"actions"`
	ReadAt     *time.Time `json:"read_at"`
	CreatedAt  time.Time  `json:"created_at"`
}

func toNotificationDTO(n domain.Notification) NotificationDTO {
	return NotificationDTO{
		ID: n.ID, EventSeq: n.EventSeq, EventID: n.EventID, Type: n.Type, Source: n.Source, Severity: n.Severity,
		TaskID: n.TaskID, SessionID: n.SessionID, ApprovalID: n.ApprovalID,
		// Masked again on the way out: items stored before a secret shape was known get it too.
		Message: security.Redact(n.Message), Detail: security.Redact(n.Detail),
		Actions: n.Actions, ReadAt: n.ReadAt, CreatedAt: n.CreatedAt,
	}
}

// ApprovalDTO is the JSON shape of an approval request (also decoded by the self-test and e2e clients).
type ApprovalDTO struct {
	ID           string                `json:"id"`
	TaskID       string                `json:"task_id"`
	SessionID    string                `json:"session_id"`
	Provider     string                `json:"provider"`
	Action       string                `json:"action"`
	Target       string                `json:"target"`
	Reason       string                `json:"reason"`
	RiskLevel    string                `json:"risk_level"`
	ToolInput    string                `json:"tool_input"`
	InputCut     bool                  `json:"input_cut"`
	Status       domain.ApprovalStatus `json:"status"`
	DecisionNote string                `json:"decision_note"`
	DecidedAt    *time.Time            `json:"decided_at"`
	CreatedAt    time.Time             `json:"created_at"`
	ExpiresAt    time.Time             `json:"expires_at"`
	TargetShown  string                `json:"target_shown"`
	InboxFit     bool                  `json:"inbox_fit"`
}

func toApprovalDTO(a domain.ApprovalRequest) ApprovalDTO {
	return ApprovalDTO{
		ID: a.ID, TaskID: a.TaskID, SessionID: a.SessionID, Provider: a.Provider, Action: a.Action, Target: a.Target,
		Reason: a.Reason, RiskLevel: a.RiskLevel, ToolInput: a.ToolInput, InputCut: a.InputCut, Status: a.Status,
		DecisionNote: a.DecisionNote, DecidedAt: a.DecidedAt, CreatedAt: a.CreatedAt, ExpiresAt: a.ExpiresAt,
		TargetShown: a.TargetShown, InboxFit: a.InboxFit,
	}
}

// AgentUsageDTO is the JSON shape of one agent usage record (also decoded by the self-test and e2e clients).
type AgentUsageDTO struct {
	ID                  int64     `json:"id"`
	TaskID              string    `json:"task_id"`
	Provider            string    `json:"provider"`
	SessionID           string    `json:"session_id"`
	Model               string    `json:"model"` // "" when the source named none
	InputTokens         int64     `json:"input_tokens"`
	OutputTokens        int64     `json:"output_tokens"`
	CacheReadTokens     int64     `json:"cache_read_tokens"`
	CacheCreationTokens int64     `json:"cache_creation_tokens"`
	CostUSD             *float64  `json:"cost_usd"`
	Source              string    `json:"source"`
	CreatedAt           time.Time `json:"created_at"`
	UpdatedAt           time.Time `json:"updated_at"`
}

func toAgentUsageDTO(u domain.AgentUsage) AgentUsageDTO {
	return AgentUsageDTO{
		ID: u.ID, TaskID: u.TaskID, Provider: u.Provider, SessionID: u.SessionID, Model: u.Model, InputTokens: u.InputTokens,
		OutputTokens: u.OutputTokens, CacheReadTokens: u.CacheReadTokens, CacheCreationTokens: u.CacheCreationTokens,
		CostUSD: u.CostUSD, Source: u.Source, CreatedAt: u.CreatedAt, UpdatedAt: u.UpdatedAt,
	}
}

type hostMetricDTO struct {
	ID             int64     `json:"id"`
	CPUPercent     float64   `json:"cpu_percent"`
	MemPercent     float64   `json:"mem_percent"`
	DiskPercent    float64   `json:"disk_percent"`
	Load1          float64   `json:"load1"`
	ActiveSessions int       `json:"active_sessions"`
	RunningTasks   int       `json:"running_tasks"`
	CreatedAt      time.Time `json:"created_at"`
}

func toHostMetricDTO(m domain.HostMetric) hostMetricDTO {
	return hostMetricDTO{ID: m.ID, CPUPercent: m.CPUPercent, MemPercent: m.MemPercent, DiskPercent: m.DiskPercent,
		Load1: m.Load1, ActiveSessions: m.ActiveSessions, RunningTasks: m.RunningTasks, CreatedAt: m.CreatedAt}
}

type commandHistoryDTO struct {
	ID        int64     `json:"id"`
	Input     string    `json:"input"`
	Command   string    `json:"command"`
	Args      string    `json:"args"`
	Status    string    `json:"status"`
	Result    string    `json:"result"`
	CreatedAt time.Time `json:"created_at"`
}

func toCommandHistoryDTO(h domain.CommandHistory) commandHistoryDTO {
	return commandHistoryDTO{ID: h.ID, Input: h.Input, Command: h.Command, Args: h.Args, Status: h.Status,
		Result: h.Result, CreatedAt: h.CreatedAt}
}

type auditLogDTO struct {
	ID        int64     `json:"id"`
	Actor     string    `json:"actor"`
	Action    string    `json:"action"`
	Target    string    `json:"target"`
	Detail    string    `json:"detail"`
	CreatedAt time.Time `json:"created_at"`
}

func toAuditLogDTO(l domain.AuditLog) auditLogDTO {
	return auditLogDTO{ID: l.ID, Actor: l.Actor, Action: l.Action, Target: l.Target, Detail: l.Detail, CreatedAt: l.CreatedAt}
}

// mapAll maps a list, keeping nil as nil so an empty result is encoded as before.
func mapAll[T, D any](xs []T, f func(T) D) []D {
	if xs == nil {
		return nil
	}
	out := make([]D, len(xs))
	for i, x := range xs {
		out[i] = f(x)
	}
	return out
}

// nonNilStrings returns s, or an empty slice for nil, so the JSON is [] rather than null.
func nonNilStrings(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}
