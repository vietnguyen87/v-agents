// Package notification turns important events into persisted inbox entries.
package notification

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/security"
)

// ErrNotFound means no Inbox entry has the requested id.
var ErrNotFound = errors.New("notification not found")

// Action is a client-side action offered on a notification (the same button type the task
// sheet uses).
type Action = domain.Action

// notifiable lists event types that create inbox entries and their default actions.
// Host threshold events are left out: they offer nothing to act on, so they stay in
// the event stream and the Resources tab instead of interrupting the user. "Mark done"
// (complete) closes a finished task from the item that shows its last message; the web
// app offers it only on the newest item of a task that is still waiting.
var notifiable = map[string][]Action{
	event.AgentStarted:        {{ID: "open_task", Label: "Open task"}, {ID: "open_terminal", Label: "Open terminal"}},
	event.AgentCompleted:      {{ID: "open_task", Label: "Open task"}},
	event.AgentFailed:         {{ID: "open_task", Label: "Open task"}, {ID: "open_terminal", Label: "Open terminal"}},
	event.AgentWaitingInput:   {{ID: "open_terminal", Label: "Open terminal"}, {ID: "open_task", Label: "Open task"}, {ID: "complete", Label: "Mark done"}},
	event.AgentStalled:        {{ID: "open_terminal", Label: "Open terminal"}},
	event.AgentPermission:     {{ID: "approve", Label: "Approve"}, {ID: "reject", Label: "Reject"}, {ID: "open_terminal", Label: "Open terminal"}},
	event.AgentApproval:       {{ID: "approve", Label: "Approve"}, {ID: "reject", Label: "Reject"}, {ID: "open_terminal", Label: "Open terminal"}},
	event.SessionDisconnected: {{ID: "open_task", Label: "Open task"}},
	event.ToolCompleted:       {{ID: "open_task", Label: "Open task"}},
	event.MergeRequestUpdated: {},
	event.WorktreeWarning:     {{ID: "open_task", Label: "Open task"}},
}

// Inbox stores and queries notifications.
type Inbox struct {
	repo Repository
	now  domain.Clock
	log  *slog.Logger
}

func NewInbox(repo Repository, now domain.Clock, log *slog.Logger) *Inbox {
	return &Inbox{repo: repo, now: now, log: log}
}

// Project is the event bus projector: it runs inside the event's transaction.
func (n *Inbox) Project(ctx context.Context, ev domain.Event) error {
	actions, ok := notifiable[ev.Type]
	if !ok {
		return nil
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(ev.Payload), &payload)
	approvalID, _ := payload["approval_id"].(string)
	detail, _ := payload["last_message"].(string)
	if ev.Type == event.WorktreeWarning {
		detail, _ = payload["detail"].(string) // redacted by the publisher (task.warningDetail)
	}
	if approvalID == "" {
		// Without a structured approval, approve/reject cannot be offered: the user
		// answers the provider's own prompt in the terminal.
		filtered := actions[:0:0]
		for _, a := range actions {
			if a.ID != "approve" && a.ID != "reject" {
				filtered = append(filtered, a)
			}
		}
		actions = filtered
	}
	if ev.TaskID == "" {
		filtered := actions[:0:0]
		for _, a := range actions {
			if a.ID != "open_task" && a.ID != "open_terminal" && a.ID != "complete" {
				filtered = append(filtered, a)
			}
		}
		actions = filtered
	}
	raw, _ := json.Marshal(actions)
	rec := domain.Notification{
		ID: uuid.NewString(), EventSeq: ev.Seq, EventID: ev.ID, Type: ev.Type, Source: ev.Source,
		Severity: ev.Severity, TaskID: ev.TaskID, SessionID: ev.SessionID, ApprovalID: approvalID,
		Message: ev.Message, Detail: detail, Actions: string(raw), CreatedAt: ev.CreatedAt,
	}
	if ev.Type == event.AgentStarted {
		// The user started the task: keep the entry as history without counting it unread.
		readAt := ev.CreatedAt
		rec.ReadAt = &readAt
	}
	return n.repo.Insert(ctx, rec)
}

// Filter narrows List results.
type Filter struct {
	UnreadOnly bool
	Type       string
	Severity   string
	TaskID     string
	SinceSeq   int64
	Limit      int
}

// List returns notifications newest first: at most f.Limit, 100 when the limit is unset
// or above 500.
func (n *Inbox) List(ctx context.Context, f Filter) ([]domain.Notification, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	return n.repo.List(ctx, f)
}

// LastReplies returns, per task id, the agent's newest stored reply: the detail of the
// task's latest agent.waiting_for_input notification, cut to maxRunes runes with "…" when cut.
// Tasks without a stored reply are absent.
func (n *Inbox) LastReplies(ctx context.Context, taskIDs []string, maxRunes int) (map[string]string, error) {
	if len(taskIDs) == 0 {
		return map[string]string{}, nil
	}
	out, err := n.repo.LatestDetails(ctx, taskIDs, event.AgentWaitingInput)
	if err != nil {
		return nil, err
	}
	for id, d := range out {
		d = security.Redact(d) // before the cut, so a secret cut in half is not left readable
		out[id] = d
		if rs := []rune(d); maxRunes > 0 && len(rs) > maxRunes {
			out[id] = string(rs[:maxRunes]) + "…"
		}
	}
	return out, nil
}

// Latest holds the event_seq of a task's newest prompt items: the newest waiting-for-input
// item and the newest approval item (structured request or startup screen).
type Latest struct{ Reply, Permission int64 }

// LatestSeqs returns, per listed task, the seq of its newest prompt items. It looks at all
// stored items, so a filtered or cut list still knows which of its items is the newest.
func (n *Inbox) LatestSeqs(ctx context.Context, taskIDs []string) (map[string]Latest, error) {
	out := map[string]Latest{}
	if len(taskIDs) == 0 {
		return out, nil
	}
	rows, err := n.repo.MaxSeqs(ctx, taskIDs, []string{event.AgentWaitingInput, event.AgentPermission, event.AgentApproval})
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		l := out[r.TaskID]
		if r.Type == event.AgentWaitingInput {
			l.Reply = r.Seq
		} else {
			l.Permission = max(l.Permission, r.Seq)
		}
		out[r.TaskID] = l
	}
	return out, nil
}

// UnreadCount returns the number of unread notifications, 0 when it cannot be read.
func (n *Inbox) UnreadCount(ctx context.Context) int64 {
	c, err := n.repo.CountUnread(ctx)
	if err != nil {
		n.log.Warn("inbox: counting unread entries failed", "err", err)
	}
	return c
}

// MarkRead marks one notification read. Marking an already-read entry is a no-op.
func (n *Inbox) MarkRead(ctx context.Context, id string) (domain.Notification, error) {
	rec, err := n.repo.Get(ctx, id)
	if err != nil {
		return rec, ErrNotFound
	}
	if rec.ReadAt == nil {
		now := n.now()
		if _, err := n.repo.MarkRead(ctx, ReadScope{ID: id}, now); err != nil {
			return rec, err
		}
		rec.ReadAt = &now
	}
	return rec, nil
}

// MarkAllRead marks unread notifications read and returns how many changed. A non-empty
// taskID limits it to that task's entries (the user opened the task).
func (n *Inbox) MarkAllRead(ctx context.Context, taskID string) int64 {
	c, err := n.repo.MarkRead(ctx, ReadScope{TaskID: taskID}, n.now())
	if err != nil {
		n.log.Warn("inbox: marking entries read failed", "task", taskID, "err", err)
	}
	return c
}

// MarkWaitingInputRead marks a task's unread waiting-for-input entries read: the user
// answered the question they announce.
func (n *Inbox) MarkWaitingInputRead(ctx context.Context, taskID string) error {
	_, err := n.repo.MarkRead(ctx, ReadScope{TaskID: taskID, Type: event.AgentWaitingInput}, n.now())
	return err
}

// Prune deletes read notifications older than the retention window.
func (n *Inbox) Prune(ctx context.Context, retention time.Duration) error {
	return n.repo.DeleteReadBefore(ctx, n.now().Add(-retention))
}
