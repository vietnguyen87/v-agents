// Package notification turns important events into persisted inbox entries.
package notification

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/storage"
)

// Action is a client-side action offered on a notification.
type Action struct {
	ID    string `json:"id"` // open_task | open_terminal | approve | reject | complete
	Label string `json:"label"`
}

// notifiable lists event types that create inbox entries and their default actions.
// Host threshold events are left out: they offer nothing to act on, so they stay in
// the event stream and the Resources tab instead of interrupting the user. "Mark done"
// (complete) closes a finished task from the item that shows its last message; the web
// app offers it only on the newest item of a task that is still waiting.
var notifiable = map[string][]Action{
	event.AgentStarted:        {{"open_task", "Open task"}, {"open_terminal", "Open terminal"}},
	event.AgentCompleted:      {{"open_task", "Open task"}},
	event.AgentFailed:         {{"open_task", "Open task"}, {"open_terminal", "Open terminal"}},
	event.AgentWaitingInput:   {{"open_terminal", "Open terminal"}, {"open_task", "Open task"}, {"complete", "Mark done"}},
	event.AgentPermission:     {{"approve", "Approve"}, {"reject", "Reject"}, {"open_terminal", "Open terminal"}},
	event.AgentApproval:       {{"approve", "Approve"}, {"reject", "Reject"}, {"open_terminal", "Open terminal"}},
	event.SessionDisconnected: {{"open_task", "Open task"}},
	event.ToolCompleted:       {{"open_task", "Open task"}},
	event.MergeRequestUpdated: {},
	event.WorktreeWarning:     {{"open_task", "Open task"}},
}

// Inbox stores and queries notifications.
type Inbox struct{ db *gorm.DB }

func NewInbox(db *gorm.DB) *Inbox { return &Inbox{db: db} }

// Hook is registered on the event bus; it runs inside the event's transaction.
func (n *Inbox) Hook(tx *gorm.DB, ev storage.Event) error {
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
	rec := storage.Notification{
		ID: uuid.NewString(), EventSeq: ev.Seq, EventID: ev.ID, Type: ev.Type, Source: ev.Source,
		Severity: ev.Severity, TaskID: ev.TaskID, SessionID: ev.SessionID, ApprovalID: approvalID,
		Message: ev.Message, Detail: detail, Actions: string(raw), CreatedAt: ev.CreatedAt,
	}
	if ev.Type == event.AgentStarted {
		// The user started the task: keep the entry as history without counting it unread.
		readAt := ev.CreatedAt
		rec.ReadAt = &readAt
	}
	return tx.Create(&rec).Error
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

// List returns notifications newest first.
func (n *Inbox) List(f Filter) ([]storage.Notification, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 100
	}
	tx := n.db.Model(&storage.Notification{}).Where("event_seq > ?", f.SinceSeq)
	if f.UnreadOnly {
		tx = tx.Where("read_at IS NULL")
	}
	if f.Type != "" {
		tx = tx.Where("type = ?", f.Type)
	}
	if f.Severity != "" {
		tx = tx.Where("severity = ?", f.Severity)
	}
	if f.TaskID != "" {
		tx = tx.Where("task_id = ?", f.TaskID)
	}
	var out []storage.Notification
	return out, tx.Order("event_seq DESC").Limit(f.Limit).Find(&out).Error
}

// LastReplies returns, per task id, the agent's newest stored reply: the detail of the
// task's latest agent.waiting_for_input notification, cut to maxRunes runes with "…" when cut.
// Tasks without a stored reply are absent. One query for the whole id list.
func (n *Inbox) LastReplies(taskIDs []string, maxRunes int) (map[string]string, error) {
	out := map[string]string{}
	if len(taskIDs) == 0 {
		return out, nil
	}
	var rows []struct{ TaskID, Detail string }
	err := n.db.Raw(`SELECT n.task_id, n.detail FROM notifications n
		JOIN (SELECT task_id, MAX(event_seq) AS seq FROM notifications
		      WHERE type = ? AND detail <> '' AND task_id IN ? GROUP BY task_id) last
		  ON n.task_id = last.task_id AND n.event_seq = last.seq
		WHERE n.type = ?`, event.AgentWaitingInput, taskIDs, event.AgentWaitingInput).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if rs := []rune(r.Detail); maxRunes > 0 && len(rs) > maxRunes {
			r.Detail = string(rs[:maxRunes]) + "…"
		}
		out[r.TaskID] = r.Detail
	}
	return out, nil
}

// Latest holds the event_seq of a task's newest prompt items: the newest waiting-for-input
// item and the newest approval item (structured request or startup screen).
type Latest struct{ Reply, Permission int64 }

// LatestSeqs returns, per listed task, the seq of its newest prompt items. It looks at all
// stored items, so a filtered or cut list still knows which of its items is the newest.
func (n *Inbox) LatestSeqs(taskIDs []string) (map[string]Latest, error) {
	out := map[string]Latest{}
	if len(taskIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		TaskID, Type string
		Seq          int64
	}
	err := n.db.Raw(`SELECT task_id, type, MAX(event_seq) AS seq FROM notifications
		WHERE task_id IN ? AND type IN ? GROUP BY task_id, type`,
		taskIDs, []string{event.AgentWaitingInput, event.AgentPermission, event.AgentApproval}).Scan(&rows).Error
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

// UnreadCount returns the number of unread notifications.
func (n *Inbox) UnreadCount() int64 {
	var c int64
	n.db.Model(&storage.Notification{}).Where("read_at IS NULL").Count(&c)
	return c
}

// MarkRead marks one notification read. Marking an already-read entry is a no-op.
func (n *Inbox) MarkRead(id string) (storage.Notification, error) {
	var rec storage.Notification
	if err := n.db.First(&rec, "id = ?", id).Error; err != nil {
		return rec, errors.New("notification not found")
	}
	if rec.ReadAt == nil {
		now := time.Now().UTC()
		rec.ReadAt = &now
		if err := n.db.Model(&rec).Update("read_at", now).Error; err != nil {
			return rec, err
		}
	}
	return rec, nil
}

// MarkAllRead marks unread notifications read and returns how many changed. A non-empty
// taskID limits it to that task's entries (the user opened the task).
func (n *Inbox) MarkAllRead(taskID string) int64 {
	q := n.db.Model(&storage.Notification{}).Where("read_at IS NULL")
	if taskID != "" {
		q = q.Where("task_id = ?", taskID)
	}
	return q.Update("read_at", time.Now().UTC()).RowsAffected
}
