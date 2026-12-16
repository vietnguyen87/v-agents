package notification

import (
	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

// ItemState is what is true now about a stored Inbox entry, which is a snapshot of the
// moment it happened.
type ItemState struct {
	// Open: the item still needs the user (answer the approval, the startup screen or the reply).
	Open bool
	// Outcome is set only on an item that needed the user and no longer does: how it ended.
	Outcome string
	// InboxFit: an open approval whose whole request fits the one-line quick Approve.
	InboxFit bool
	// Questions of an open agent question (Claude's AskUserQuestion), answered in the Inbox.
	// Nil when the stored input was cut: then it is answered in the terminal.
	Questions []approval.Question
}

// Outcome values of a closed item.
const (
	OutcomeAnswered      = "answered" // startup screen left while the task went on
	OutcomeReplied       = "replied"  // the task went on after this question
	OutcomeClosed        = "closed"   // the approval or the task is no longer stored
	OutcomeTaskCompleted = "task_completed"
	OutcomeTaskCancelled = "task_cancelled"
	OutcomeTaskFailed    = "task_failed"
)

// ItemStates returns the current state of each entry, aligned with ns. approvals and tasks
// hold the entries' approval requests and tasks by id (a missing one is no longer stored);
// latest holds, per task, the seq of its newest prompt items.
//
// A structured approval is open while it is pending; otherwise its outcome is the request's
// status. A startup screen (an approval item with no request) is open while it is its task's
// newest approval item and the task waits for approval. A waiting-for-input item is open
// while it is its task's newest one and the interactive task still waits for input. Other
// types are never open and get no outcome.
func ItemStates(ns []domain.Notification, approvals map[string]domain.ApprovalRequest,
	tasks map[string]domain.Task, latest map[string]Latest) []ItemState {
	out := make([]ItemState, len(ns))
	for i, n := range ns {
		var st ItemState
		t, hasTask := tasks[n.TaskID]
		switch {
		case (n.Type == event.AgentPermission || n.Type == event.AgentApproval) && n.ApprovalID != "":
			a, ok := approvals[n.ApprovalID]
			switch {
			case !ok:
				st.Outcome = OutcomeClosed
			case a.Status == domain.ApprovalPending:
				st.Open, st.InboxFit = true, a.InboxFit
				if a.Action == approval.AskUserQuestion && !a.InputCut {
					st.Questions, _ = approval.Questions(a.ToolInput)
				}
			default:
				st.Outcome = string(a.Status)
			}
		case n.Type == event.AgentPermission || n.Type == event.AgentApproval:
			st.Open = hasTask && t.Status == domain.StatusWaitingForApproval && n.EventSeq == latest[n.TaskID].Permission
			if !st.Open {
				st.Outcome = taskOutcome(t, hasTask, OutcomeAnswered)
			}
		case n.Type == event.AgentWaitingInput:
			st.Open = hasTask && t.Status == domain.StatusWaitingForInput && t.Mode == agent.ModeInteractive &&
				n.EventSeq == latest[n.TaskID].Reply
			if !st.Open {
				st.Outcome = taskOutcome(t, hasTask, OutcomeReplied)
			}
		}
		out[i] = st
	}
	return out
}

// taskOutcome names how a closed item ended: by its task's end, or `moved` when the task went on.
func taskOutcome(t domain.Task, ok bool, moved string) string {
	if !ok {
		return OutcomeClosed
	}
	switch t.Status {
	case domain.StatusCompleted:
		return OutcomeTaskCompleted
	case domain.StatusCancelled:
		return OutcomeTaskCancelled
	case domain.StatusFailed:
		return OutcomeTaskFailed
	}
	return moved
}
