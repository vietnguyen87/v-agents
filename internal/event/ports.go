package event

import (
	"context"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// Store keeps events. It joins the transaction carried in ctx.
type Store interface {
	// NextSessionSeq returns the next per-session order number for sessionID.
	NextSessionSeq(ctx context.Context, sessionID string) (int64, error)
	// Append stores e and sets e.Seq, the global cursor.
	Append(ctx context.Context, e *domain.Event) error
	// Query returns matching events in ascending seq order, at most q.Limit.
	Query(ctx context.Context, q Query) ([]domain.Event, error)
	// LatestSeq returns the newest stored cursor, 0 when there is none.
	LatestSeq(ctx context.Context) (int64, error)
	// DeleteBefore removes events created before cutoff.
	DeleteBefore(ctx context.Context, cutoff time.Time) error
}

// Projector derives records (Inbox entries) from an event. It runs inside the event's
// transaction, before live delivery, so derived records exist when clients receive the
// event. Its error rolls the event back.
type Projector func(ctx context.Context, ev domain.Event) error
