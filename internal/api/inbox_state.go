package api

import (
	"time"

	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/notification"
)

// inboxItem is a stored notification (a snapshot of the moment it happened) plus what is true
// about it now, so the web app shows the Inbox from one request.
type inboxItem struct {
	NotificationDTO
	// Open: the item still needs the user (answer the approval, the startup screen or the reply).
	Open bool `json:"open"`
	// Outcome is set only on an item that needed the user and no longer does: how it ended.
	Outcome string `json:"outcome,omitempty"`
	// InboxFit: an open approval whose whole request fits the one-line quick Approve.
	InboxFit bool     `json:"inbox_fit,omitempty"`
	Task     *taskRef `json:"task,omitempty"`
	// Questions of an open agent question (Claude's AskUserQuestion), answered in the Inbox.
	// Nil (absent from the JSON) when the stored input was cut: then it is answered in the terminal.
	Questions []approval.Question `json:"questions,omitempty"`
}

// taskRef is the part of the item's task the Inbox shows: its state and where it runs.
type taskRef struct {
	Status       domain.TaskStatus `json:"status"`
	Mode         string            `json:"mode"`
	RepositoryID string            `json:"repository_id"`
	RepoPath     string            `json:"repo_path"`
	WorkingDir   string            `json:"working_dir"`
	RepoName     string            `json:"repo_name"` // domain.RepoName
}

// inboxItems attaches the current state of each notification (notification.ItemStates
// decides it) and the part of its task the Inbox shows.
func inboxItems(ns []domain.Notification, approvals map[string]domain.ApprovalRequest,
	tasks map[string]domain.Task, latest map[string]notification.Latest, repos []domain.Repository) []inboxItem {
	states := notification.ItemStates(ns, approvals, tasks, latest)
	out := make([]inboxItem, len(ns))
	for i, n := range ns {
		st := states[i]
		it := inboxItem{NotificationDTO: toNotificationDTO(n), Open: st.Open, Outcome: st.Outcome,
			InboxFit: st.InboxFit, Questions: st.Questions}
		if t, ok := tasks[n.TaskID]; ok {
			it.Task = &taskRef{Status: t.Status, Mode: t.Mode, RepositoryID: t.RepositoryID, RepoPath: t.RepoPath, WorkingDir: t.WorkingDir,
				RepoName: domain.RepoName(t, repos)}
		}
		out[i] = it
	}
	return out
}

// inboxCardDTO is one card of GET /inbox: the stored entry, its state, and what the card
// offers (notification.ViewItems decides it). Older replies folded into it carry only their
// ids and times; their text loads on tap.
type inboxCardDTO struct {
	ID           string                `json:"id"`
	Type         string                `json:"type"`
	Severity     string                `json:"severity"`
	TaskID       string                `json:"task_id"`
	SessionID    string                `json:"session_id"`
	ApprovalID   string                `json:"approval_id"`
	Message      string                `json:"message"`
	Detail       string                `json:"detail"`
	CreatedAt    time.Time             `json:"created_at"`
	ReadAt       *time.Time            `json:"read_at"`
	Open         bool                  `json:"open"`
	Outcome      string                `json:"outcome,omitempty"`
	InboxFit     bool                  `json:"inbox_fit,omitempty"`
	Questions    []approval.Question   `json:"questions,omitempty"`
	RepoName     string                `json:"repo_name"`
	TaskStatus   domain.TaskStatus     `json:"task_status"`
	CardActions  []notification.Action `json:"card_actions"`
	ReplyAllowed bool                  `json:"reply_allowed"`
	Earlier      []earlierReplyDTO     `json:"earlier,omitempty"`
}

type earlierReplyDTO struct {
	ID        string     `json:"id"`
	CreatedAt time.Time  `json:"created_at"`
	ReadAt    *time.Time `json:"read_at"`
}

func toInboxCardDTO(it notification.ViewItem) inboxCardDTO {
	n := toNotificationDTO(it.Notification) // redacts message and detail
	out := inboxCardDTO{ID: n.ID, Type: n.Type, Severity: n.Severity, TaskID: n.TaskID, SessionID: n.SessionID,
		ApprovalID: n.ApprovalID, Message: n.Message, Detail: n.Detail, CreatedAt: n.CreatedAt, ReadAt: n.ReadAt,
		Open: it.Open, Outcome: it.Outcome, InboxFit: it.InboxFit, Questions: it.Questions, RepoName: it.RepoName,
		TaskStatus: it.TaskStatus, CardActions: it.CardActions, ReplyAllowed: it.ReplyAllowed}
	for _, e := range it.Earlier {
		out.Earlier = append(out.Earlier, earlierReplyDTO{ID: e.ID, CreatedAt: e.CreatedAt, ReadAt: e.ReadAt})
	}
	return out
}
