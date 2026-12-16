package command

import (
	"context"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/resource"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/task"
	"github.com/vietnguyen87/v-agents/internal/usage"
)

// HistoryRepository keeps executed and refused commands. It joins the transaction carried
// in ctx.
type HistoryRepository interface {
	Insert(ctx context.Context, h domain.CommandHistory) error
	// Recent returns at most limit entries, newest first.
	Recent(ctx context.Context, limit int) ([]domain.CommandHistory, error)
}

// Events publishes what a command did.
type Events interface {
	Publish(ctx context.Context, d event.Draft) (domain.Event, error)
}

// Auditor records executed commands.
type Auditor interface {
	Record(ctx context.Context, actor, action, target, detail string)
}

// Tasks is the part of the task manager the built-in commands use.
type Tasks interface {
	List(ctx context.Context, f task.ListFilter) ([]domain.Task, error)
	FindByPrefix(ctx context.Context, prefix string) (domain.Task, error)
	Start(ctx context.Context, id, actor string) (domain.Task, error)
	Cancel(ctx context.Context, id, actor string) (domain.Task, error)
	LiveSession(ctx context.Context, sessionID string) (task.SessionStatus, error)
}

// Usage reports provider-reported totals.
type Usage interface {
	Summary(ctx context.Context, since time.Time) ([]usage.ProviderTotal, error)
}

// Host reports the latest host sample.
type Host interface {
	Last() resource.Snapshot
}

// Repositories lists registered repositories and the filesystem boundary they live in.
type Repositories interface {
	FindRepository(ctx context.Context, idOrName string) (domain.Repository, error)
	ListRepositories(ctx context.Context) ([]domain.Repository, error)
	Guard() *security.PathGuard
	IsGitRepo(dir string) bool
	CurrentBranch(dir string) string
	// Git runs a read-only git command in dir.
	Git(dir string, args ...string) (string, error)
}
