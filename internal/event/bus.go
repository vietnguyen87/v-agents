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

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// Event types visible to clients.
const (
	TaskCreated       = "task.created"
	TaskStatusChanged = "task.status_changed"
	AgentStarted      = "agent.started"
	AgentCompleted    = "agent.completed"
	AgentFailed       = "agent.failed"
	AgentWaitingInput = "agent.waiting_for_input"
	AgentPermission   = "agent.permission_requested"
	// AgentStalled reports an interactive RUNNING task with no hook and an unchanged screen
	// for a while (payload quiet_minutes). An alert only: the task's state does not change.
	AgentStalled = "agent.stalled"
	// AgentStopFailure records Claude Code's StopFailure hook: a turn that ended on an API
	// error (rate limit, expired login, provider error). Payload "keys" lists the hook's
	// fields and "raw" holds the redacted, capped payload. Recorded only, to learn the
	// payload and how often it happens: no Inbox item, push or state change.
	AgentStopFailure    = "agent.stop_failure"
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
//
// Live delivery runs after commit, once the connection is free, so two publishers can
// reach it in the opposite order of their seqs. Subscribers drop events at or below
// their cursor, so the bus delivers in seq order: an event that arrives ahead of an
// earlier seq is held until that seq is delivered, or for holdTimeout at most (the
// earlier event's delivery may never come, e.g. after a panic in its commit callbacks).
type Bus struct {
	store      Store
	tx         domain.TxRunner
	now        domain.Clock
	log        *slog.Logger
	projectors []Projector

	subMu sync.Mutex // guards subs and the delivery order below
	subs  map[*Subscriber]struct{}
	next  int64                  // seq to deliver next; 0 until known
	held  map[int64]domain.Event // committed events waiting for an earlier seq
	skip  *time.Timer            // gives up waiting for the missing seq (armed while held is not empty)
	gen   int                    // skip timer generation: a timer from an older generation does nothing
}

// holdTimeout bounds how long a committed event waits for an earlier seq to be delivered.
var holdTimeout = time.Second // var: tests shorten it

// NewBus returns a bus that delivers from the seq after the newest stored event.
func NewBus(store Store, tx domain.TxRunner, now domain.Clock, log *slog.Logger) *Bus {
	b := &Bus{store: store, tx: tx, now: now, log: log, subs: map[*Subscriber]struct{}{}, held: map[int64]domain.Event{}}
	// With no stored event (a new database, or retention removed them all) the next seq is
	// unknown: the counter keeps rising past deleted events, so delivery starts at the first
	// event delivered.
	if latest, err := store.LatestSeq(context.Background()); err != nil {
		log.Warn("reading the latest event seq failed; live order starts at the first event", "err", err)
	} else if latest > 0 {
		b.next = latest + 1
	}
	return b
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
		b.tx.AfterCommit(ctx, func() { b.deliver(stored) })
		return nil
	})
	if err != nil {
		b.log.Error("event publish failed", "type", d.Type, "err", err)
		return rec, err
	}
	return rec, nil
}

// deliver fans rec out in seq order: it holds rec while an earlier seq is still missing,
// and releases every held event that rec makes contiguous.
func (b *Bus) deliver(rec domain.Event) {
	b.subMu.Lock()
	defer b.subMu.Unlock()
	switch {
	case b.next == 0 || rec.Seq == b.next:
		b.fanoutLocked(rec)
		b.next = rec.Seq + 1
		b.releaseLocked()
	case rec.Seq < b.next:
		// Its turn was skipped after holdTimeout: late is better than never for
		// subscribers without a cursor; the others drop it.
		b.fanoutLocked(rec)
	default:
		b.held[rec.Seq] = rec
		if b.skip == nil {
			b.armSkipLocked()
		}
	}
}

func (b *Bus) armSkipLocked() {
	b.gen++
	gen := b.gen
	b.skip = time.AfterFunc(holdTimeout, func() { b.skipMissing(gen) })
}

// releaseLocked delivers the held events that follow b.next without a gap, and re-arms
// or stops the skip timer for what is left.
func (b *Bus) releaseLocked() {
	for {
		rec, ok := b.held[b.next]
		if !ok {
			break
		}
		delete(b.held, b.next)
		b.fanoutLocked(rec)
		b.next++
	}
	if b.skip != nil {
		b.skip.Stop()
		b.skip = nil
		b.gen++ // a timer that already fired and waits for the lock must not skip
	}
	if len(b.held) > 0 {
		b.armSkipLocked()
	}
}

// skipMissing stops waiting for the missing seq: delivery resumes at the oldest held event.
func (b *Bus) skipMissing(gen int) {
	b.subMu.Lock()
	defer b.subMu.Unlock()
	if gen != b.gen || len(b.held) == 0 {
		return
	}
	b.skip = nil
	first := int64(0)
	for seq := range b.held {
		if first == 0 || seq < first {
			first = seq
		}
	}
	b.log.Warn("event seq missing from live delivery; skipped", "from", b.next, "to", first-1)
	b.next = first
	b.releaseLocked()
}

func (b *Bus) fanoutLocked(rec domain.Event) {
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
	// Latest keeps the newest q.Limit matches instead of the oldest; the result is
	// still in ascending seq order. Replay after a cursor leaves it off.
	Latest bool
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
