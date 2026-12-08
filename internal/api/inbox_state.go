package api

import (
	"personal-ai-workspace/internal/agent"
	"personal-ai-workspace/internal/approval"
	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/notification"
	"personal-ai-workspace/internal/storage"
)

// inboxItem is a stored notification (a snapshot of the moment it happened) plus what is true
// about it now, so the web app shows the Inbox from one request.
type inboxItem struct {
	notificationDTO
	// Open: the item still needs the user (answer the approval, the startup screen or the reply).
	Open bool `json:"open"`
	// Outcome is set only on an item that needed the user and no longer does: how it ended.
	Outcome string `json:"outcome,omitempty"`
	// InboxFit: an open approval whose whole request fits the one-line quick Approve.
	InboxFit bool     `json:"inbox_fit,omitempty"`
	Task     *taskRef `json:"task,omitempty"`
	// Questions of an open agent question (Claude's AskUserQuestion), answered in the Inbox.
	// Absent when the stored input was cut: then it is answered in the terminal.
	Questions []approval.Question `json:"questions,omitempty"`
}

// taskRef is the part of the item's task the Inbox shows: its state and where it runs.
type taskRef struct {
	Status       storage.TaskStatus `json:"status"`
	Mode         string             `json:"mode"`
	RepositoryID string             `json:"repository_id"`
	RepoPath     string             `json:"repo_path"`
	WorkingDir   string             `json:"working_dir"`
}

// Outcome values of a closed item.
const (
	outcomeAnswered      = "answered" // startup screen left while the task went on
	outcomeReplied       = "replied"  // the task went on after this question
	outcomeClosed        = "closed"   // the approval or the task is no longer stored
	outcomeTaskCompleted = "task_completed"
	outcomeTaskCancelled = "task_cancelled"
	outcomeTaskFailed    = "task_failed"
)

// inboxItems attaches the current state to each notification. A structured approval is open
// while it is pending; otherwise its outcome is the request's status. A startup screen (an
// approval item with no request) is open while it is its task's newest approval item and the
// task waits for approval. A waiting-for-input item is open while it is its task's newest one
// and the interactive task still waits for input. Other types are never open and get no outcome.
func inboxItems(ns []domain.Notification, approvals map[string]storage.ApprovalRequest,
	tasks map[string]storage.Task, latest map[string]notification.Latest) []inboxItem {
	out := make([]inboxItem, len(ns))
	for i, n := range ns {
		it := inboxItem{notificationDTO: toNotificationDTO(n)}
		t, hasTask := tasks[n.TaskID]
		if hasTask {
			it.Task = &taskRef{Status: t.Status, Mode: t.Mode, RepositoryID: t.RepositoryID, RepoPath: t.RepoPath, WorkingDir: t.WorkingDir}
		}
		switch {
		case (n.Type == event.AgentPermission || n.Type == event.AgentApproval) && n.ApprovalID != "":
			a, ok := approvals[n.ApprovalID]
			switch {
			case !ok:
				it.Outcome = outcomeClosed
			case a.Status == storage.ApprovalPending:
				it.Open, it.InboxFit = true, a.InboxFit
				if a.Action == approval.AskUserQuestion && !a.InputCut {
					it.Questions, _ = approval.Questions(a.ToolInput)
				}
			default:
				it.Outcome = string(a.Status)
			}
		case n.Type == event.AgentPermission || n.Type == event.AgentApproval:
			it.Open = hasTask && t.Status == storage.StatusWaitingForApproval && n.EventSeq == latest[n.TaskID].Permission
			if !it.Open {
				it.Outcome = taskOutcome(t, hasTask, outcomeAnswered)
			}
		case n.Type == event.AgentWaitingInput:
			it.Open = hasTask && t.Status == storage.StatusWaitingForInput && t.Mode == agent.ModeInteractive &&
				n.EventSeq == latest[n.TaskID].Reply
			if !it.Open {
				it.Outcome = taskOutcome(t, hasTask, outcomeReplied)
			}
		}
		out[i] = it
	}
	return out
}

// taskOutcome names how a closed item ended: by its task's end, or `moved` when the task went on.
func taskOutcome(t storage.Task, ok bool, moved string) string {
	if !ok {
		return outcomeClosed
	}
	switch t.Status {
	case storage.StatusCompleted:
		return outcomeTaskCompleted
	case storage.StatusCancelled:
		return outcomeTaskCancelled
	case storage.StatusFailed:
		return outcomeTaskFailed
	}
	return moved
}
