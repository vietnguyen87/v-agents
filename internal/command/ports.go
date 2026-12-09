package command

import (
	"context"
	"time"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/resource"
	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/task"
	"personal-ai-workspace/internal/usage"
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
	List(f task.ListFilter) ([]storage.Task, error)
	FindByPrefix(prefix string) (storage.Task, error)
	Start(id, actor string) (storage.Task, error)
	Cancel(id, actor string) (storage.Task, error)
	LiveSession(sessionID string) (task.SessionStatus, error)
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
}
