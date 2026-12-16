package notification

import (
	"encoding/json"
	"strings"

	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

// Inbox filters the phone offers (GET /inbox?filter=).
const (
	FilterAll       = "all"
	FilterUnread    = "unread"
	FilterApprovals = "approvals"
	FilterProblems  = "problems"
)

// ViewItem is one Inbox card as the phone shows it: the stored entry, its current state,
// and what the card offers.
type ViewItem struct {
	domain.Notification
	ItemState
	RepoName   string            // where its task works (domain.RepoName); "" when the task is gone
	TaskStatus domain.TaskStatus // "" when the task is gone
	// CardActions are the card's buttons, in order.
	CardActions []Action
	// ReplyAllowed: the card shows a reply box (an open question and web input enabled).
	ReplyAllowed bool
	// Earlier holds the task's older waiting-for-input entries folded into this card,
	// newest first. Only their ids and times are meant to be sent: the text loads on tap.
	Earlier []domain.Notification
}

// ViewItems turns the listed entries (newest first) and their states (aligned with ns,
// from ItemStates) into Inbox cards:
//   - agent.started is dropped (the user started the task; it stays in the task's Timeline);
//   - filter: unread = not read; approvals = open permission or approval items;
//     problems = not info and without an outcome (an answered item is history, not a problem);
//   - a task's older waiting-for-input entries fold into its newest one, since only the
//     newest reply is something to act on;
//   - approve/reject only on an open structured approval that is not an agent question
//     (answered in place); Approve becomes Review when the request does not fit the one-line
//     quick Approve, so a request is approved only once it was shown whole;
//   - Mark done only where the reply box shows.
//
// webInput is terminal.web_input_enabled: without it no reply can be sent from the phone.
func ViewItems(ns []domain.Notification, states []ItemState, tasks map[string]domain.Task,
	repos []domain.Repository, filter string, webInput bool) []ViewItem {
	out := make([]ViewItem, 0, len(ns))
	head := map[string]int{} // task id -> index in out of its newest waiting-for-input card
	for i, n := range ns {
		st := states[i]
		if n.Type == event.AgentStarted || !matches(filter, n, st) {
			continue
		}
		if n.Type == event.AgentWaitingInput && n.TaskID != "" {
			if h, ok := head[n.TaskID]; ok {
				out[h].Earlier = append(out[h].Earlier, n)
				continue
			}
			head[n.TaskID] = len(out)
		}
		it := ViewItem{Notification: n, ItemState: st}
		if t, ok := tasks[n.TaskID]; ok {
			it.RepoName, it.TaskStatus = domain.RepoName(t, repos), t.Status
		}
		it.ReplyAllowed = n.Type == event.AgentWaitingInput && st.Open && webInput
		it.CardActions = cardActions(n, st, it.ReplyAllowed)
		out = append(out, it)
	}
	return out
}

func matches(filter string, n domain.Notification, st ItemState) bool {
	switch filter {
	case FilterUnread:
		return n.ReadAt == nil
	case FilterApprovals:
		return st.Open && (n.Type == event.AgentPermission || n.Type == event.AgentApproval)
	case FilterProblems:
		return n.Severity != event.SevInfo && st.Outcome == ""
	}
	return true
}

func cardActions(n domain.Notification, st ItemState, replyAllowed bool) []Action {
	var stored []Action
	_ = json.Unmarshal([]byte(n.Actions), &stored)
	decidable := st.Open && n.ApprovalID != "" && !answerable(st.Questions)
	out := make([]Action, 0, len(stored))
	for _, a := range stored {
		switch a.ID {
		case "approve", "reject":
			if !decidable {
				continue
			}
			if a.ID == "approve" && !st.InboxFit {
				a = Action{ID: "open_task", Label: "Review"}
			}
		case "complete":
			if !replyAllowed {
				continue
			}
		}
		out = append(out, a)
	}
	return out
}

// answerable reports whether the questions can be answered on the phone: each has text and
// a list of options. Otherwise the item keeps Approve/Reject, as the phone shows no question form.
func answerable(qs []approval.Question) bool {
	if len(qs) == 0 {
		return false
	}
	for _, q := range qs {
		if strings.TrimSpace(q.Question) == "" || q.Options == nil {
			return false
		}
	}
	return true
}
