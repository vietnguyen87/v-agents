// Package event is the in-process event bus. Every published event is stored first
// (giving it a global cursor "seq" and a per-session order), then fanned out to live
// subscribers once its transaction commits. Clients that miss events replay them from
// the store.
package event

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"

	"personal-ai-workspace/internal/domain"
)

// Event types visible to clients.
const (
	TaskCreated         = "task.created"
	TaskStatusChanged   = "task.status_changed"
	AgentStarted        = "agent.started"
	AgentCompleted      = "agent.completed"
	AgentFailed         = "agent.failed"
	AgentWaitingInput   = "agent.waiting_for_input"
	AgentPermission     = "agent.permission_requested"
	AgentApproval       = "agent.approval_requested"
	ApprovalDecided     = "approval.decided"
	SessionDisconnected = "session.disconnected"
	HostThreshold       = "host.threshold_exceeded"
	ToolCompleted       = "tool.completed"
	MergeRequestUpdated = "merge_request.updated"
	UsageUpdated        = "usage.updated"
	// WorktreeWarning reports a worktree problem that did not stop the task: local files
	// not copied in (payload kind "include_copy") or a worktree kept on archive
	// ("worktree_kept"). Payload "detail" holds redacted "path — reason" lines.
	WorktreeWarning = "worktree.warning"
	// CheckRecorded reports a stored test, build or lint result (payload kind, check,
	// result, session_id). It refreshes the phone's checks block and never notifies.
	CheckRecorded = "check.recorded"
)

// Severity levels.
const (
	SevInfo     = "info"
	SevWarning  = "warning"
	SevCritical = "critical"
)

// Draft is what publishers construct. Seq, SessionSeq, ID and CreatedAt are assigned on
// publish.
type Draft struct {
	Type      string
	Source    string
	Severity  string
	TaskID    string
	SessionID string
	Message   string
	Payload   map[string]any
}

// Subscriber receives live events. Lagged is closed when the subscriber fell behind
// and must replay from the store.
type Subscriber struct {
	C      chan domain.Event
	Lagged chan struct{}
	once   sync.Once
}

// Bus stores and distributes events. Writes need no lock of their own: each publish is
// one transaction, and transactions are serialised by the store (one connection), so
// seq and session_seq stay monotonic.
type Bus struct {
	store      Store
	tx         domain.TxRunner
	now        domain.Clock
	log        *slog.Logger
	projectors []Projector

	subMu sync.Mutex
	subs  map[*Subscriber]struct{}
}

func NewBus(store Store, tx domain.TxRunner, now domain.Clock, log *slog.Logger) *Bus {
	return &Bus{store: store, tx: tx, now: now, log: log, subs: map[*Subscriber]struct{}{}}
}

// AddProjector registers a projector. Register them all before the first Publish.
func (b *Bus) AddProjector(p Projector) { b.projectors = append(b.projectors, p) }

// Publish stores d, runs the projectors in the same transaction and, once that commits,
// delivers the event to subscribers. Inside an outer transaction (ctx carries one),
// delivery waits for the outer commit and is dropped on rollback, so subscribers never
// see an event that was not stored. It returns the stored event.
func (b *Bus) Publish(ctx context.Context, d Draft) (domain.Event, error) {
	if d.Severity == "" {
		d.Severity = SevInfo
	}
	payload := "{}"
	if d.Payload != nil {
		if raw, err := json.Marshal(d.Payload); err == nil {
			payload = string(raw)
		}
	}
	rec := domain.Event{
		ID: uuid.NewString(), Type: d.Type, Source: d.Source, Severity: d.Severity,
		TaskID: d.TaskID, SessionID: d.SessionID, Message: d.Message, Payload: payload,
		CreatedAt: b.now(),
	}
	err := b.tx.WithinTx(ctx, func(ctx context.Context) error {
		if rec.SessionID != "" {
			n, err := b.store.NextSessionSeq(ctx, rec.SessionID)
			if err != nil {
				return err
			}
			rec.SessionSeq = n
		}
		if err := b.store.Append(ctx, &rec); err != nil {
			return err
		}
		for _, p := range b.projectors {
			if err := p(ctx, rec); err != nil {
				return err
			}
		}
		stored := rec
		b.tx.AfterCommit(ctx, func() { b.fanout(stored) })
		return nil
	})
	if err != nil {
		b.log.Error("event publish failed", "type", d.Type, "err", err)
		return rec, err
	}
	return rec, nil
}

func (b *Bus) fanout(rec domain.Event) {
	b.subMu.Lock()
	defer b.subMu.Unlock()
	for s := range b.subs {
		select {
		case s.C <- rec:
		default:
			s.once.Do(func() { close(s.Lagged) })
			delete(b.subs, s)
		}
	}
}

// Subscribe registers a live subscriber. Call Unsubscribe when done.
func (b *Bus) Subscribe() *Subscriber {
	s := &Subscriber{C: make(chan domain.Event, 256), Lagged: make(chan struct{})}
	b.subMu.Lock()
	b.subs[s] = struct{}{}
	b.subMu.Unlock()
	return s
}

func (b *Bus) Unsubscribe(s *Subscriber) {
	b.subMu.Lock()
	delete(b.subs, s)
	b.subMu.Unlock()
}

// SubscriberCount reports live subscribers (connected clients).
func (b *Bus) SubscriberCount() int {
	b.subMu.Lock()
	defer b.subMu.Unlock()
	return len(b.subs)
}

// Query filters stored events.
type Query struct {
	SinceSeq  int64
	TaskID    string
	SessionID string
	Types     []string
	Limit     int
}

// List returns stored events in ascending seq order: at most q.Limit, 200 when the
// limit is unset or above 1000.
func (b *Bus) List(ctx context.Context, q Query) ([]domain.Event, error) {
	if q.Limit <= 0 || q.Limit > 1000 {
		q.Limit = 200
	}
	return b.store.Query(ctx, q)
}

// LatestSeq returns the newest stored cursor, 0 when it cannot be read.
func (b *Bus) LatestSeq(ctx context.Context) int64 {
	v, err := b.store.LatestSeq(ctx)
	if err != nil {
		b.log.Warn("reading the latest event seq failed", "err", err)
	}
	return v
}

// Prune deletes events older than the retention window.
func (b *Bus) Prune(ctx context.Context, retention time.Duration) error {
	return b.store.DeleteBefore(ctx, b.now().Add(-retention))
}
