package usage

import (
	"context"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// Repository keeps usage rows, one per task session. It joins the transaction carried in
// ctx.
type Repository interface {
	// Upsert stores u, or replaces the counters, cost, source and updated_at of the row
	// with the same task and session.
	Upsert(ctx context.Context, u domain.AgentUsage) error
	// UpdatedSince returns rows updated at or after since (all rows for the zero time),
	// in insertion order.
	UpdatedSince(ctx context.Context, since time.Time) ([]domain.AgentUsage, error)
	ForTask(ctx context.Context, taskID string) ([]domain.AgentUsage, error)
}
