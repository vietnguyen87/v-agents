package notification

import (
	"testing"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

func TestItemStates(t *testing.T) {
	const question = `{"questions":[{"question":"Which database?","header":"DB","options":[{"label":"SQLite","description":"file"}],"multiSelect":false}]}`
	approvalItem := domain.Notification{Type: event.AgentPermission, TaskID: "t", ApprovalID: "a", EventSeq: 5}
	screen := domain.Notification{Type: event.AgentPermission, TaskID: "t", EventSeq: 5} // startup screen: no request
	waiting := domain.Notification{Type: event.AgentWaitingInput, TaskID: "t", EventSeq: 5}
	task := func(s domain.TaskStatus, mode string) map[string]domain.Task {
		return map[string]domain.Task{"t": {ID: "t", Status: s, Mode: mode}}
	}
	newest := map[string]Latest{"t": {Reply: 5, Permission: 5}}
	older := map[string]Latest{"t": {Reply: 9, Permission: 9}}

	for _, tc := range []struct {
		name      string
		n         domain.Notification
		approvals map[string]domain.ApprovalRequest
		tasks     map[string]domain.Task
		latest    map[string]Latest
		want      ItemState
		questions int
	}{
		{name: "approval pending", n: approvalItem,
			approvals: map[string]domain.ApprovalRequest{"a": {Status: domain.ApprovalPending, Action: "Bash", InboxFit: true}},
			want:      ItemState{Open: true, InboxFit: true}},
		{name: "approval pending, does not fit", n: approvalItem,
			approvals: map[string]domain.ApprovalRequest{"a": {Status: domain.ApprovalPending, Action: "Bash"}},
			want:      ItemState{Open: true}},
		{name: "agent question pending", n: approvalItem,
			approvals: map[string]domain.ApprovalRequest{"a": {Status: domain.ApprovalPending, Action: approval.AskUserQuestion, ToolInput: question}},
			want:      ItemState{Open: true}, questions: 1},
		{name: "agent question with cut input", n: approvalItem,
			approvals: map[string]domain.ApprovalRequest{"a": {Status: domain.ApprovalPending, Action: approval.AskUserQuestion, ToolInput: question, InputCut: true}},
			want:      ItemState{Open: true}},
		{name: "approval decided", n: approvalItem,
			approvals: map[string]domain.ApprovalRequest{"a": {Status: domain.ApprovalRejected}},
			want:      ItemState{Outcome: "rejected"}},
		{name: "agent question answered", n: approvalItem,
			approvals: map[string]domain.ApprovalRequest{"a": {Status: domain.ApprovalAnswered, Action: approval.AskUserQuestion, ToolInput: question}},
			want:      ItemState{Outcome: "answered"}},
		{name: "approval no longer stored", n: approvalItem, want: ItemState{Outcome: OutcomeClosed}},
		{name: "agent approval type, pending", n: domain.Notification{Type: event.AgentApproval, TaskID: "t", ApprovalID: "a"},
			approvals: map[string]domain.ApprovalRequest{"a": {Status: domain.ApprovalPending}},
			want:      ItemState{Open: true}},

		{name: "startup screen, newest, task waiting", n: screen, tasks: task(domain.StatusWaitingForApproval, agent.ModeInteractive),
			latest: newest, want: ItemState{Open: true}},
		{name: "startup screen, not newest", n: screen, tasks: task(domain.StatusWaitingForApproval, agent.ModeInteractive),
			latest: older, want: ItemState{Outcome: OutcomeAnswered}},
		{name: "startup screen, task went on", n: screen, tasks: task(domain.StatusRunning, agent.ModeInteractive),
			latest: newest, want: ItemState{Outcome: OutcomeAnswered}},
		{name: "startup screen, task completed", n: screen, tasks: task(domain.StatusCompleted, agent.ModeInteractive),
			latest: newest, want: ItemState{Outcome: OutcomeTaskCompleted}},
		{name: "startup screen, task cancelled", n: screen, tasks: task(domain.StatusCancelled, agent.ModeInteractive),
			latest: newest, want: ItemState{Outcome: OutcomeTaskCancelled}},
		{name: "startup screen, task failed", n: screen, tasks: task(domain.StatusFailed, agent.ModeInteractive),
			latest: newest, want: ItemState{Outcome: OutcomeTaskFailed}},
		{name: "startup screen, task no longer stored", n: screen, latest: newest, want: ItemState{Outcome: OutcomeClosed}},
		{name: "agent approval type, startup screen", n: domain.Notification{Type: event.AgentApproval, TaskID: "t", EventSeq: 5},
			tasks: task(domain.StatusWaitingForApproval, agent.ModeInteractive), latest: newest, want: ItemState{Open: true}},

		{name: "waiting input, newest, interactive", n: waiting, tasks: task(domain.StatusWaitingForInput, agent.ModeInteractive),
			latest: newest, want: ItemState{Open: true}},
		{name: "waiting input, headless", n: waiting, tasks: task(domain.StatusWaitingForInput, agent.ModeHeadless),
			latest: newest, want: ItemState{Outcome: OutcomeReplied}},
		{name: "waiting input, not newest", n: waiting, tasks: task(domain.StatusWaitingForInput, agent.ModeInteractive),
			latest: older, want: ItemState{Outcome: OutcomeReplied}},
		{name: "waiting input, task went on", n: waiting, tasks: task(domain.StatusRunning, agent.ModeInteractive),
			latest: newest, want: ItemState{Outcome: OutcomeReplied}},
		{name: "waiting input, task failed", n: waiting, tasks: task(domain.StatusFailed, agent.ModeInteractive),
			latest: newest, want: ItemState{Outcome: OutcomeTaskFailed}},
		{name: "waiting input, task no longer stored", n: waiting, latest: newest, want: ItemState{Outcome: OutcomeClosed}},

		{name: "other type", n: domain.Notification{Type: event.AgentCompleted, TaskID: "t", EventSeq: 5},
			tasks: task(domain.StatusCompleted, agent.ModeInteractive), latest: newest, want: ItemState{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ItemStates([]domain.Notification{tc.n}, tc.approvals, tc.tasks, tc.latest)
			if len(got) != 1 {
				t.Fatalf("got %d states for 1 notification", len(got))
			}
			st := got[0]
			if st.Open != tc.want.Open || st.Outcome != tc.want.Outcome || st.InboxFit != tc.want.InboxFit || len(st.Questions) != tc.questions {
				t.Fatalf("got %+v, want %+v with %d questions", st, tc.want, tc.questions)
			}
			if tc.questions > 0 && st.Questions[0].Question != "Which database?" {
				t.Fatalf("questions %+v", st.Questions)
			}
		})
	}
}

// States line up with the notifications they describe.
func TestItemStatesKeepsOrder(t *testing.T) {
	ns := []domain.Notification{
		{Type: event.AgentPermission, ApprovalID: "gone"},
		{Type: event.AgentCompleted},
		{Type: event.AgentPermission, ApprovalID: "a"},
	}
	got := ItemStates(ns, map[string]domain.ApprovalRequest{"a": {Status: domain.ApprovalPending}}, nil, nil)
	if len(got) != 3 || got[0].Outcome != OutcomeClosed || got[1].Open || got[1].Outcome != "" || !got[2].Open {
		t.Fatalf("got %+v", got)
	}
}
