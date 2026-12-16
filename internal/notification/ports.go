package notification

import (
	"context"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

// Repository keeps Inbox entries. It joins the transaction carried in ctx.
type Repository interface {
	Insert(ctx context.Context, n domain.Notification) error
	// Get returns the entry with id, or ErrNotFound.
	Get(ctx context.Context, id string) (domain.Notification, error)
	// List returns entries matching f, newest event first, at most f.Limit.
	List(ctx context.Context, f Filter) ([]domain.Notification, error)
	// LatestDetails returns, per listed task, the detail of its newest entry of type typ
	// with a non-empty detail. Tasks without one are absent.
	LatestDetails(ctx context.Context, taskIDs []string, typ string) (map[string]string, error)
	// MaxSeqs returns, per listed task and listed type, the newest event_seq.
	MaxSeqs(ctx context.Context, taskIDs, types []string) ([]TypeSeq, error)
	CountUnread(ctx context.Context) (int64, error)
	// MarkRead sets read_at to at on the unread entries in scope and returns how many
	// changed.
	MarkRead(ctx context.Context, scope ReadScope, at time.Time) (int64, error)
	// DeleteReadBefore removes entries created before cutoff that were read.
	DeleteReadBefore(ctx context.Context, cutoff time.Time) error
}

// TypeSeq is a task's newest event_seq for one notification type.
type TypeSeq struct {
	TaskID, Type string
	Seq          int64
}

// ReadScope selects unread entries to mark read. Empty fields match any value.
type ReadScope struct{ ID, TaskID, Type string }

// Sender delivers an alert outside the app: Web Push to the user's phones, a Teams
// webhook. reached reports whether at least one destination accepted it. A Sender
// drops the excerpt itself unless its user setting allows it.
type Sender interface {
	Send(ctx context.Context, p Push) (reached bool, err error)
}

// EventSource is the part of the event bus the alert loop reads: live events plus replay
// by cursor.
type EventSource interface {
	Subscribe() *event.Subscriber
	Unsubscribe(s *event.Subscriber)
	List(ctx context.Context, q event.Query) ([]domain.Event, error)
	LatestSeq(ctx context.Context) int64
}

// SubscriptionRepository keeps Web Push subscriptions. It joins the transaction carried
// in ctx.
type SubscriptionRepository interface {
	// ByEndpoint returns the row for endpoint, whoever owns it.
	ByEndpoint(ctx context.Context, endpoint string) (domain.PushSubscription, bool, error)
	// Save inserts s or replaces the row with its ID.
	Save(ctx context.Context, s domain.PushSubscription) error
	// KeepNewest deletes tokenID's rows beyond the newest n (by created_at, then id).
	KeepNewest(ctx context.Context, tokenID string, n int) error
	// DeleteUnusable deletes rows made with another key than keyHash, or owned by a revoked
	// or missing client token.
	DeleteUnusable(ctx context.Context, keyHash string) error
	WithKey(ctx context.Context, keyHash string) ([]domain.PushSubscription, error)
	Owned(ctx context.Context, tokenID, endpoint string) (domain.PushSubscription, bool, error)
	DeleteOwned(ctx context.Context, tokenID, endpoint string) (bool, error)
	Delete(ctx context.Context, id string) error
	// RecordSuccess sets the last success time and clears the last error.
	RecordSuccess(ctx context.Context, id string, at time.Time) error
	RecordError(ctx context.Context, id, msg string, at time.Time) error
}
