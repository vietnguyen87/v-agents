// Package event is the in-process event bus. Every published event is persisted to
// SQLite first (giving it a global cursor "seq" and a per-session order), then fanned
// out to live subscribers. Clients that miss events replay them from the database.
package event

import (
	"encoding/json"
	"log/slog"
	"sync"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"personal-ai-workspace/internal/storage"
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

// Event is what publishers construct. Seq/SessionSeq/ID/CreatedAt are assigned on publish.
type Event struct {
	Type      string
	Source    string
	Severity  string
	TaskID    string
	SessionID string
	Message   string
	Payload   map[string]any
}

// Hook runs synchronously after an event is stored and before it is delivered,
// so derived records (notifications) exist when clients receive the event.
type Hook func(tx *gorm.DB, ev storage.Event) error

// Subscriber receives live events. Lagged is closed when the subscriber fell behind
// and must replay from the database.
type Subscriber struct {
	C      chan storage.Event
	Lagged chan struct{}
	once   sync.Once
}

// Bus persists and distributes events.
type Bus struct {
	db  *gorm.DB
	log *slog.Logger

	mu    sync.Mutex // serialises writes so seq and session_seq are monotonic
	hooks []Hook

	subMu sync.Mutex
	subs  map[*Subscriber]struct{}
}

func NewBus(db *gorm.DB, log *slog.Logger) *Bus {
	return &Bus{db: db, log: log, subs: map[*Subscriber]struct{}{}}
}

// AddHook registers a post-persist hook.
func (b *Bus) AddHook(h Hook) { b.hooks = append(b.hooks, h) }

// Publish stores e and delivers it to subscribers. It returns the stored record.
func (b *Bus) Publish(e Event) (storage.Event, error) {
	if e.Severity == "" {
		e.Severity = SevInfo
	}
	payload := "{}"
	if e.Payload != nil {
		if raw, err := json.Marshal(e.Payload); err == nil {
			payload = string(raw)
		}
	}
	rec := storage.Event{
		ID: uuid.NewString(), Type: e.Type, Source: e.Source, Severity: e.Severity,
		TaskID: e.TaskID, SessionID: e.SessionID, Message: e.Message, Payload: payload,
		CreatedAt: time.Now().UTC(),
	}
	b.mu.Lock()
	err := b.db.Transaction(func(tx *gorm.DB) error {
		if rec.SessionID != "" {
			var last int64
			tx.Raw(`SELECT COALESCE(MAX(session_seq), 0) FROM events WHERE session_id = ?`, rec.SessionID).Scan(&last)
			rec.SessionSeq = last + 1
		}
		if err := tx.Create(&rec).Error; err != nil {
			return err
		}
		for _, h := range b.hooks {
			if err := h(tx, rec); err != nil {
				return err
			}
		}
		return nil
	})
	b.mu.Unlock()
	if err != nil {
		b.log.Error("event publish failed", "type", e.Type, "err", err)
		return rec, err
	}
	b.fanout(rec)
	return rec, nil
}

func (b *Bus) fanout(rec storage.Event) {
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
	s := &Subscriber{C: make(chan storage.Event, 256), Lagged: make(chan struct{})}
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

// List returns stored events in ascending seq order.
func (b *Bus) List(q Query) ([]storage.Event, error) {
	if q.Limit <= 0 || q.Limit > 1000 {
		q.Limit = 200
	}
	tx := b.db.Model(&storage.Event{}).Where("seq > ?", q.SinceSeq)
	if q.TaskID != "" {
		tx = tx.Where("task_id = ?", q.TaskID)
	}
	if q.SessionID != "" {
		tx = tx.Where("session_id = ?", q.SessionID)
	}
	if len(q.Types) > 0 {
		tx = tx.Where("type IN ?", q.Types)
	}
	var out []storage.Event
	return out, tx.Order("seq ASC").Limit(q.Limit).Find(&out).Error
}

// LatestSeq returns the newest stored cursor.
func (b *Bus) LatestSeq() int64 {
	var v int64
	b.db.Raw(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&v)
	return v
}

// Prune deletes events (and their notifications) older than the retention window.
func (b *Bus) Prune(retention time.Duration) {
	cutoff := time.Now().UTC().Add(-retention)
	b.db.Where("created_at < ?", cutoff).Delete(&storage.Event{})
	b.db.Where("created_at < ? AND read_at IS NOT NULL", cutoff).Delete(&storage.Notification{})
}
