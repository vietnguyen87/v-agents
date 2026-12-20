package api

import (
	"context"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/command"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/notification"
	"github.com/vietnguyen87/v-agents/internal/resource"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/task"
	"github.com/vietnguyen87/v-agents/internal/usage"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

// The interfaces below name only what the handlers call. internal/app wires the concrete
// modules; tests may pass fakes.

// Tasks serves the task, session, diff, check, worktree and agent hook endpoints.
type Tasks interface {
	Create(ctx context.Context, req task.CreateRequest, actor string) (domain.Task, error)
	Get(ctx context.Context, id string) (domain.Task, error)
	ByIDs(ctx context.Context, ids []string) (map[string]domain.Task, error)
	List(ctx context.Context, f task.ListFilter) ([]domain.Task, error)
	Counts(ctx context.Context) map[domain.TaskStatus]int64
	Start(ctx context.Context, id, actor string) (domain.Task, error)
	Resume(ctx context.Context, id, actor string) (domain.Task, error)
	Cancel(ctx context.Context, id, actor string) (domain.Task, error)
	Complete(ctx context.Context, id, actor string) (domain.Task, error)
	Archive(ctx context.Context, id, actor string, opt task.ArchiveOptions) (task.TaskResult, error)
	Reply(ctx context.Context, taskID, text, actor string) (domain.Task, error)
	SendInput(ctx context.Context, sessionID, text string, keys []string, actor string) error
	Resize(ctx context.Context, sessionID string, cols, rows int) error
	Output(ctx context.Context, sessionID string, lines int, ansi bool) (string, bool, error)
	Sessions(ctx context.Context, activeOnly bool) ([]domain.AgentSession, error)
	LiveSession(ctx context.Context, id string) (task.SessionStatus, error)
	Diff(ctx context.Context, id string) (task.TaskDiff, error)
	DiffFile(ctx context.Context, id, path, actor string) (task.FileDiff, error)
	Checks(ctx context.Context, id string) (task.CheckList, error)
	Verify(ctx context.Context, id, actor string) (task.VerifyRun, error)
	VerifyAction(ctx context.Context, t domain.Task) task.VerifyAction
	WorktreePreview(ctx context.Context, id string) (workspace.Preview, error)
	RemoveWorktree(ctx context.Context, id, actor, lossHash string) (task.TaskResult, error)
	HandleHook(ctx context.Context, provider, hookEvent, taskID, token string, body []byte) (agent.HookDecision, error)
	DefaultBaseRef(repoName string) string
	DefaultIsolation(repoName string) string
	MaxConcurrent() int
}

// Approvals serves the approval endpoints.
type Approvals interface {
	List(ctx context.Context, status, taskID string, limit int) ([]domain.ApprovalRequest, error)
	ByIDs(ctx context.Context, ids []string) (map[string]domain.ApprovalRequest, error)
	Decide(ctx context.Context, resp approval.Response) (domain.ApprovalRequest, error)
	Answer(ctx context.Context, id, taskID string, answers map[string]string) (domain.ApprovalRequest, error)
}

// Inbox serves the Inbox endpoints and the Inbox state of task lists.
type Inbox interface {
	List(ctx context.Context, f notification.Filter) ([]domain.Notification, error)
	UnreadCount(ctx context.Context) int64
	MarkRead(ctx context.Context, id string) (domain.Notification, error)
	MarkAllRead(ctx context.Context, taskID string) int64
	LatestSeqs(ctx context.Context, taskIDs []string) (map[string]notification.Latest, error)
	LastReplies(ctx context.Context, taskIDs []string, maxRunes int) (map[string]string, error)
}

// Events serves the event list and the event WebSocket.
type Events interface {
	List(ctx context.Context, q event.Query) ([]domain.Event, error)
	LatestSeq(ctx context.Context) int64
	Subscribe() *event.Subscriber
	Unsubscribe(s *event.Subscriber)
	SubscriberCount() int
}

// Tokens authenticates client tokens.
type Tokens interface {
	Verify(ctx context.Context, secret, remote string) (domain.ClientToken, error)
}

// Audit records and lists security-relevant actions.
type Audit interface {
	Record(ctx context.Context, actor, action, target, detail string)
	Recent(ctx context.Context, limit int) ([]domain.AuditLog, error)
}

// Providers lists the agent CLIs and their capabilities.
type Providers interface {
	List() []agent.Status
	Get(id string) (agent.Provider, error)
	Detect(p agent.Provider) (bool, string)
}

// Repositories serves the repository endpoints.
type Repositories interface {
	ListRepositories(ctx context.Context) ([]domain.Repository, error)
	AddRepository(ctx context.Context, name, path string) (domain.Repository, error)
	Guard() *security.PathGuard
}

// Monitor serves the host status and metric endpoints.
type Monitor interface {
	Last() resource.Snapshot
	History(ctx context.Context, since time.Time, limit int) ([]domain.HostMetric, error)
	SetThresholds(th resource.Thresholds) error
}

// Usage serves agent usage, cost and plan limits.
type Usage interface {
	Summary(ctx context.Context, since time.Time) ([]usage.ProviderTotal, error)
	ForTask(ctx context.Context, taskID string) ([]domain.AgentUsage, error)
	Cards(ctx context.Context, period usage.Period, now time.Time, agents []usage.AgentInfo) (usage.Cards, error)
}

// Commands serves the command endpoints.
type Commands interface {
	List() []command.Command
	Execute(ctx context.Context, req command.ExecuteRequest, actor string) (command.Result, error)
	History(ctx context.Context, limit int) ([]domain.CommandHistory, error)
}

// Terminals reports on the tmux server the agent sessions run in.
type Terminals interface {
	Available() (bool, string)
	SocketName() string
}

// Power reports whether the computer is kept awake.
type Power interface {
	Active() bool
}

// Push sends Web Push alerts.
type Push interface {
	PublicKey() string
	KeyHash() string
	Test(ctx context.Context, s notification.Sub) error
}

// PushSubscriptions stores the push subscriptions of client tokens.
type PushSubscriptions interface {
	Upsert(ctx context.Context, tokenID, endpoint string, p256dh, auth []byte, keyHash string) error
	Owned(ctx context.Context, tokenID, endpoint string) (domain.PushSubscription, bool, error)
	OwnedSub(ctx context.Context, tokenID, endpoint string) (notification.Sub, bool, error)
	DeleteOwned(ctx context.Context, tokenID, endpoint string) (bool, error)
}

// HostInfo reads facts about this computer that a client needs to connect to it.
type HostInfo interface {
	// SSHHostKeyFingerprints returns the fingerprint of each SSH host key, as
	// `ssh-keygen -lf` prints it.
	SSHHostKeyFingerprints() []string
}
