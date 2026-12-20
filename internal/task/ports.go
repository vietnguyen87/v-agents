package task

import (
	"context"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/terminal"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

// Repository stores tasks. It joins the transaction carried in ctx.
type Repository interface {
	Insert(ctx context.Context, t domain.Task) error
	// Get returns ErrNotFound when no task has the id.
	Get(ctx context.Context, id string) (domain.Task, error)
	ByIDs(ctx context.Context, ids []string) ([]domain.Task, error)
	// List returns matching tasks, most recently active first, at most f.Limit.
	List(ctx context.Context, f ListFilter) ([]domain.Task, error)
	// WithIDPrefix returns at most limit tasks whose id starts with prefix.
	WithIDPrefix(ctx context.Context, prefix string, limit int) ([]domain.Task, error)
	// CountByStatus counts non-archived tasks per status.
	CountByStatus(ctx context.Context) (map[domain.TaskStatus]int64, error)
	// CountActive counts tasks occupying an execution slot (domain.TaskStatus.Active).
	CountActive(ctx context.Context) (int64, error)
	// CountInMainCheckout counts the active tasks other than excludeID that work in
	// repoPath's main checkout (no worktree of their own).
	CountInMainCheckout(ctx context.Context, repoPath, excludeID string) (int64, error)
	// OldestQueued returns the QUEUED task created first; ok is false when none is queued.
	OldestQueued(ctx context.Context) (t domain.Task, ok bool, err error)
	// IdleFinished returns at most limit finished (domain.TaskStatus.Terminal), unarchived
	// tasks whose last activity is before `before`, least recently active first.
	IdleFinished(ctx context.Context, before time.Time, limit int) ([]domain.Task, error)
	// ApplyTransition stores tr and the facts written with it, and returns the task as
	// stored afterwards.
	ApplyTransition(ctx context.Context, id string, tr domain.Transition, f TransitionFacts) (domain.Task, error)
	// SetWorktree records a newly created worktree, its branch and the working directory in it.
	SetWorktree(ctx context.Context, id, path, branch, workingDir string) error
	// SetWorktreeRemovedAt records when hostd removed the worktree; nil means it exists again.
	SetWorktreeRemovedAt(ctx context.Context, id string, at *time.Time) error
	// Archive hides the task from the default list; worktreeRemovedAt, when set, is
	// recorded with it.
	Archive(ctx context.Context, id string, worktreeRemovedAt *time.Time) error
	Touch(ctx context.Context, id string, at time.Time) error
	SetProviderSessionID(ctx context.Context, id, providerSessionID string) error
}

// TransitionFacts are the columns a transition writes besides the status. Zero values are
// left alone.
type TransitionFacts struct {
	// Launch is set when an agent session starts: the new session, its hook token, the
	// provider session it resumes ("" for a new conversation), and the exit code, finish
	// time and archive flag of the previous run cleared.
	Launch *LaunchFacts
	// ExitCode is the agent process's exit status.
	ExitCode *int
	// ProviderSessionID is a conversation id learnt when the agent exited.
	ProviderSessionID string
}

// LaunchFacts is what a successful launch records with the RUNNING transition.
type LaunchFacts struct {
	SessionID         string
	ProviderSessionID string
	HookTokenHash     string
	BaseCommit        string     // "" = unchanged
	StartedAt         *time.Time // nil = unchanged (set on the first launch only)
}

// SessionStore stores agent sessions. It joins the transaction carried in ctx.
type SessionStore interface {
	Insert(ctx context.Context, s domain.AgentSession) error
	// Get returns ok=false when no session has the id.
	Get(ctx context.Context, id string) (s domain.AgentSession, ok bool, err error)
	// List returns sessions newest first, at most limit; activeOnly keeps active and exited ones.
	List(ctx context.Context, activeOnly bool, limit int) ([]domain.AgentSession, error)
	// SetState records a new state at time at; ended and lost sessions also get ended_at.
	SetState(ctx context.Context, id string, state domain.SessionState, at time.Time) error
	SetProviderSessionID(ctx context.Context, id, providerSessionID string) error
}

// CheckStore stores the check runs agents report.
type CheckStore interface {
	// InsertNew stores r unless a run with the same provider item is stored already;
	// it reports whether r was stored.
	InsertNew(ctx context.Context, r domain.CheckRun) (bool, error)
	// KeepNewest deletes the task's runs beyond the newest n (by record time).
	KeepNewest(ctx context.Context, taskID string, n int) error
	// Recent returns the task's runs, newest record first, at most limit.
	Recent(ctx context.Context, taskID string, limit int) ([]domain.CheckRun, error)
}

// CheckRunner runs a repository's verify command for hostd itself. It never uses the
// SessionRunner or tmux: Monitor reads a task's terminal session as the agent's.
type CheckRunner interface {
	// Start runs command with /bin/sh -c in dir, in a process group of its own, with stdin
	// closed and an environment built from a short allowlist (no hostd token or setting).
	// The timeout counts from now.
	Start(dir, command string, timeout time.Duration) (RunningCheck, error)
	// KillLeftover kills the process group p names, which an earlier hostd started, when its
	// leader is still that same process (a reused process id has another start time). It
	// reports whether it killed a group.
	KillLeftover(p CheckProcess) bool
}

// RunningCheck is a verify command that started.
type RunningCheck interface {
	// Process identifies its process group, so a later hostd can kill what is left of it.
	Process() CheckProcess
	// Wait returns when the command exits, its timeout passes or ctx ends; in the last two
	// cases the whole process group is killed. The group is also killed after a normal exit,
	// so no background process outlives the run.
	Wait(ctx context.Context) CheckOutcome
}

// CheckProcess identifies a verify command's process group across a hostd restart.
type CheckProcess struct {
	PGID int `json:"pgid"`
	// LeaderStart is the group leader's start time in Unix milliseconds (0: unknown).
	LeaderStart int64 `json:"leader_start"`
}

// CheckOutcome is how a verify command ended.
type CheckOutcome struct {
	// ExitCode is the command's exit status (128+n when signal n, not sent by hostd, ended
	// it); nil when hostd killed it.
	ExitCode *int
	TimedOut bool // the timeout passed; the group was killed
	Stopped  bool // Wait's ctx ended (hostd is stopping); the group was killed
	Output   string
	Duration time.Duration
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

// Workspace is everything task needs from the workspace module, split by what each use
// case needs: Create resolves Repos and GitFacts, a launch picks StartPoints and makes
// Worktrees, the diff and check views read GitFacts and Diffs.
type Workspace interface {
	Repos
	GitFacts
	StartPoints
	Diffs
	Worktrees
}

// Repos are the registered repositories and the folder boundary.
type Repos interface {
	FindRepository(ctx context.Context, idOrName string) (domain.Repository, error)
	// CheckPath resolves p and refuses it outside the allowed folders.
	CheckPath(p string) (string, error)
}

// GitFacts reads facts about a folder's git state; it changes nothing (see the workspace
// methods of the same names). HeadOrEmptyTree, with Diffs.Fingerprint, tells whether a
// recorded check is stale.
type GitFacts interface {
	IsGitRepo(dir string) bool
	Toplevel(dir string) (string, error)
	CurrentBranch(dir string) string
	HeadCommit(dir string) (string, error)
	EmptyTree(dir string) string
	ObjectExists(dir, rev string) bool
	BranchStart(dir, branch string) (string, error)
	HeadOrEmptyTree(dir string) string
}

// StartPoints resolve where a new or restored worktree starts (see the workspace
// functions of the same names).
type StartPoints interface {
	StartRef(repo, ref string) (resolve, remote, branch string, err error)
	FetchRef(repo, remote, branch string) error
	ResolveStart(repo, ref string) (string, error)
	RefUpdated(repo, ref string) string
}

// Diffs read a task's changes against its base; Fingerprint tells whether a recorded
// check is stale (see the workspace methods of the same names).
type Diffs interface {
	Changes(dir, base string) (files []workspace.FileChange, truncated bool, err error)
	FindChange(dir, base, path string) (workspace.FileChange, error)
	FilePatch(dir, base string, f workspace.FileChange) (patch string, binary, truncated bool, err error)
	Fingerprint(ctx context.Context, dir, head string) (string, error)
}

// Worktrees create, restore and remove task worktrees.
type Worktrees interface {
	CreateWorktree(repoPath, taskID, start string) (path, branch string, err error)
	RestoreWorktree(repo, wtPath, branch, base string) error
	CopyIncluded(repoPath, worktreePath string) (workspace.IncludeResult, error)
	PreviewRemoval(repo, wtPath, branch, base string) (workspace.Preview, error)
	RemoveWorktree(repo, wtPath, branch, base, confirmedHash string) (workspace.RemoveResult, workspace.Preview, error)
}

// Providers resolves the agent CLIs.
type Providers interface {
	Get(id string) (agent.Provider, error)
	// Detect reports whether the provider's CLI can run, and why not.
	Detect(p agent.Provider) (bool, string)
}

// Approvals is the permission manager: approval requests the agents' hooks wait on.
type Approvals interface {
	Timeout() time.Duration
	Create(ctx context.Context, r approval.Request) (domain.ApprovalRequest, <-chan approval.Decision, error)
	// Release drops the waiter of a request whose hook stopped listening.
	Release(id string)
	Expire(ctx context.Context, id, note string) bool
	AnsweredElsewhere(ctx context.Context, id, note string) bool
	CloseAnswered(ctx context.Context, taskID, action, target, note string) []domain.ApprovalRequest
	CancelForTask(ctx context.Context, taskID, note string)
	ExpireAllPending(ctx context.Context, note string) int64
	PendingForTask(ctx context.Context, taskID string) bool
}

// Events publishes events. Inside a transaction the event commits with it.
type Events interface {
	Publish(ctx context.Context, d event.Draft) (domain.Event, error)
}

// Auditor records security-relevant actions. It logs its own failures.
type Auditor interface {
	Record(ctx context.Context, actor, action, target, detail string)
}

// UsageRecorder stores the token usage a provider reports.
type UsageRecorder interface {
	Record(ctx context.Context, taskID, provider, sessionID string, u *agent.Usage) error
	// RecordLimits keeps plan limits reported without usage (Claude's status line).
	RecordLimits(ctx context.Context, provider string, limits []agent.Limit) error
}

// Inbox is the part of the notification Inbox that task uses.
type Inbox interface {
	// MarkWaitingInputRead marks the task's unread waiting-for-input entries read.
	MarkWaitingInputRead(ctx context.Context, taskID string) error
}

// Compile-time checks that the core services task uses satisfy its ports.
var (
	_ Approvals = (*approval.Manager)(nil)
	_ Auditor   = (*security.Auditor)(nil)
	_ Providers = (*agent.Registry)(nil)
	_ Events    = (*event.Bus)(nil)
	_ Workspace = (*workspace.Manager)(nil)
)
