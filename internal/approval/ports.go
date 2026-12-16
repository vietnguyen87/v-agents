package approval

import (
	"context"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// Repository keeps approval requests. It joins the transaction carried in ctx.
type Repository interface {
	Insert(ctx context.Context, a domain.ApprovalRequest) error
	// Get returns the request with id; ok is false when there is none.
	Get(ctx context.Context, id string) (a domain.ApprovalRequest, ok bool, err error)
	// SetStatus moves request id from status from to status to, with its note and
	// decision time, only while it still has status from. It reports whether it changed:
	// of two concurrent calls on the same request, at most one gets true.
	SetStatus(ctx context.Context, id string, from, to domain.ApprovalStatus, note string, at time.Time) (bool, error)
	// ExpireAllPending marks every pending request expired and returns how many changed.
	ExpireAllPending(ctx context.Context, note string, at time.Time) (int64, error)
	// PendingForTask returns the task's pending requests, oldest first.
	PendingForTask(ctx context.Context, taskID string) ([]domain.ApprovalRequest, error)
	// List returns requests matching f, newest first, at most f.Limit.
	List(ctx context.Context, f Filter) ([]domain.ApprovalRequest, error)
	// ByIDs returns the listed requests of any status. Unknown ids are absent.
	ByIDs(ctx context.Context, ids []string) ([]domain.ApprovalRequest, error)
}

// Filter selects requests to list. Empty fields match any value.
type Filter struct {
	Status domain.ApprovalStatus
	TaskID string
	Limit  int
}
