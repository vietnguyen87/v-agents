package notification

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

func actionsJSON(t *testing.T, typ string) string {
	t.Helper()
	b, err := json.Marshal(notifiable[typ])
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func ids(as []Action) []string {
	out := []string{}
	for _, a := range as {
		out = append(out, a.ID+":"+a.Label)
	}
	return out
}

func TestViewItemsCardActions(t *testing.T) {
	q := []approval.Question{{Question: "Which DB?", Options: []approval.Option{{Label: "SQLite"}}}}
	perm := domain.Notification{ID: "p", Type: event.AgentPermission, TaskID: "t", ApprovalID: "a", Actions: actionsJSON(t, event.AgentPermission)}
	screen := domain.Notification{ID: "s", Type: event.AgentPermission, TaskID: "t", Actions: `[{"id":"open_terminal","label":"Open terminal"}]`}
	wait := domain.Notification{ID: "w", Type: event.AgentWaitingInput, TaskID: "t", Actions: actionsJSON(t, event.AgentWaitingInput)}
	for _, tc := range []struct {
		name     string
		n        domain.Notification
		st       ItemState
		webInput bool
		want     []string
		reply    bool
	}{
		{"open approval that fits", perm, ItemState{Open: true, InboxFit: true}, true,
			[]string{"approve:Approve", "reject:Reject", "open_terminal:Open terminal"}, false},
		{"open approval too long for the line: Review", perm, ItemState{Open: true}, true,
			[]string{"open_task:Review", "reject:Reject", "open_terminal:Open terminal"}, false},
		{"decided approval", perm, ItemState{Outcome: "approved"}, true, []string{"open_terminal:Open terminal"}, false},
		{"agent question: answered in place", perm, ItemState{Open: true, InboxFit: true, Questions: q}, true,
			[]string{"open_terminal:Open terminal"}, false},
		{"question without text keeps Approve/Reject", perm,
			ItemState{Open: true, InboxFit: true, Questions: []approval.Question{{Question: " "}}}, true,
			[]string{"approve:Approve", "reject:Reject", "open_terminal:Open terminal"}, false},
		{"question without options keeps Approve/Reject", perm,
			ItemState{Open: true, InboxFit: true, Questions: []approval.Question{{Question: "Which DB?"}}}, true,
			[]string{"approve:Approve", "reject:Reject", "open_terminal:Open terminal"}, false},
		{"startup screen", screen, ItemState{Open: true}, true, []string{"open_terminal:Open terminal"}, false},
		{"open question", wait, ItemState{Open: true}, true,
			[]string{"open_terminal:Open terminal", "open_task:Open task", "complete:Mark done"}, true},
		{"open question, web input off", wait, ItemState{Open: true}, false,
			[]string{"open_terminal:Open terminal", "open_task:Open task"}, false},
		{"answered question", wait, ItemState{Outcome: OutcomeReplied}, true,
			[]string{"open_terminal:Open terminal", "open_task:Open task"}, false},
	} {
		got := ViewItems([]domain.Notification{tc.n}, []ItemState{tc.st}, nil, nil, FilterAll, tc.webInput)
		if len(got) != 1 {
			t.Fatalf("%s: %d items", tc.name, len(got))
		}
		if !reflect.DeepEqual(ids(got[0].CardActions), tc.want) || got[0].ReplyAllowed != tc.reply {
			t.Errorf("%s: actions %v reply %t, want %v reply %t", tc.name, ids(got[0].CardActions), got[0].ReplyAllowed, tc.want, tc.reply)
		}
	}
}

func TestViewItemsFiltersAndFold(t *testing.T) {
	read := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	ns := []domain.Notification{ // newest first
		{ID: "w3", Type: event.AgentWaitingInput, TaskID: "t1", Severity: event.SevWarning},
		{ID: "p1", Type: event.AgentPermission, TaskID: "t2", ApprovalID: "a", Severity: event.SevWarning},
		{ID: "w2", Type: event.AgentWaitingInput, TaskID: "t1", Severity: event.SevWarning, ReadAt: &read},
		{ID: "s1", Type: event.AgentStarted, TaskID: "t1", Severity: event.SevInfo, ReadAt: &read},
		{ID: "f1", Type: event.AgentFailed, TaskID: "t3", Severity: event.SevCritical},
		{ID: "w1", Type: event.AgentWaitingInput, TaskID: "t1", Severity: event.SevWarning},
		{ID: "c1", Type: event.AgentCompleted, TaskID: "t3", Severity: event.SevInfo, ReadAt: &read},
	}
	states := []ItemState{{Open: true}, {Open: true}, {Outcome: OutcomeReplied}, {}, {}, {Outcome: OutcomeReplied}, {}}
	tasks := map[string]domain.Task{"t1": {ID: "t1", RepoPath: "/code/app", Status: domain.StatusWaitingForInput}}
	repos := []domain.Repository{}
	view := func(filter string) (out []string, folded map[string][]string) {
		folded = map[string][]string{}
		for _, it := range ViewItems(ns, states, tasks, repos, filter, true) {
			out = append(out, it.ID)
			for _, e := range it.Earlier {
				folded[it.ID] = append(folded[it.ID], e.ID)
			}
		}
		return out, folded
	}

	all, folded := view(FilterAll)
	if !reflect.DeepEqual(all, []string{"w3", "p1", "f1", "c1"}) || !reflect.DeepEqual(folded, map[string][]string{"w3": {"w2", "w1"}}) {
		t.Errorf("all: %v folded %v", all, folded)
	}
	// Unread: the read w2 is not folded into w3; w1 (unread) is.
	if unread, folded := view(FilterUnread); !reflect.DeepEqual(unread, []string{"w3", "p1", "f1"}) ||
		!reflect.DeepEqual(folded, map[string][]string{"w3": {"w1"}}) {
		t.Errorf("unread: %v folded %v", unread, folded)
	}
	if approvals, _ := view(FilterApprovals); !reflect.DeepEqual(approvals, []string{"p1"}) {
		t.Errorf("approvals: %v", approvals)
	}
	// Problems: warnings and failures without an outcome; replied questions are history.
	if problems, folded := view(FilterProblems); !reflect.DeepEqual(problems, []string{"w3", "p1", "f1"}) || len(folded) != 0 {
		t.Errorf("problems: %v folded %v", problems, folded)
	}

	items := ViewItems(ns, states, tasks, repos, FilterAll, true)
	if items[0].RepoName != "app" || items[0].TaskStatus != domain.StatusWaitingForInput || items[2].RepoName != "" || items[2].TaskStatus != "" {
		t.Errorf("task fields: %+v / %+v", items[0], items[2])
	}
}
