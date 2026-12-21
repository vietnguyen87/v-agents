package usage

import (
	"context"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// Repository keeps usage rows, one per task session and model. It joins the transaction
// carried in ctx.
type Repository interface {
	// ReplaceSession stores rows as the whole usage of one task session, removing every
	// row the session had and the task's rows with the same non-empty SourceFile (counts
	// are cumulative per file, so a resumed session's rows include the earlier session's),
	// in one transaction. The rows keep the created_at of the first replaced row.
	ReplaceSession(ctx context.Context, taskID, sessionID string, rows []domain.AgentUsage) error
	// UpdatedSince returns rows updated at or after since (all rows for the zero time),
	// in insertion order.
	UpdatedSince(ctx context.Context, since time.Time) ([]domain.AgentUsage, error)
	ForTask(ctx context.Context, taskID string) ([]domain.AgentUsage, error)
	// WithoutModel returns rows with no model and no reported cost whose agent session
	// has a provider session id, in insertion order.
	WithoutModel(ctx context.Context) ([]PendingModel, error)
	// TaskTitles returns the title of each listed task that exists, archived ones included.
	TaskTitles(ctx context.Context, ids []string) (map[string]string, error)
	// ActiveTasks counts the running and waiting tasks of each provider.
	ActiveTasks(ctx context.Context) (map[string]int, error)
}

// PendingModel is a usage row stored without a model, with its provider session id.
type PendingModel struct {
	domain.AgentUsage
	ProviderSessionID string
}

// LimitStore keeps the newest plan-limit reading of each window, per provider. Readings are
// account-wide, not per task, and survive a restart.
type LimitStore interface {
	// Save keeps each window of limits whose ObservedAt is newer than the stored one. moved
	// reports whether a window was added or its percentage or reset time changed.
	Save(ctx context.Context, provider string, limits []domain.PlanLimit) (moved bool, err error)
	// Latest returns the stored windows of every provider, shortest window first.
	Latest(ctx context.Context) (map[string][]domain.PlanLimit, error)
}
