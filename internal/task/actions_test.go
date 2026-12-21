package task

import (
	"reflect"
	"testing"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

func TestActions(t *testing.T) {
	ids := func(as []domain.Action) []string {
		out := []string{}
		for _, a := range as {
			out = append(out, a.ID+":"+a.Label)
		}
		return out
	}
	cases := []struct {
		name string
		task domain.Task
		wt   bool
		want []string
	}{
		{"created", domain.Task{Status: domain.StatusCreated}, false, []string{"start:Start", "cancel:Cancel"}},
		{"queued", domain.Task{Status: domain.StatusQueued}, false, []string{"cancel:Cancel"}},
		{"running with a session", domain.Task{Status: domain.StatusRunning, SessionID: "s"}, true, []string{"cancel:Cancel", "open_terminal:Open terminal"}},
		{"waiting for input", domain.Task{Status: domain.StatusWaitingForInput, SessionID: "s"}, true,
			[]string{"complete:Mark done", "cancel:Cancel", "open_terminal:Open terminal"}},
		{"waiting for approval", domain.Task{Status: domain.StatusWaitingForApproval, SessionID: "s"}, false, []string{"cancel:Cancel", "open_terminal:Open terminal"}},
		{"completed, resumable, worktree", domain.Task{Status: domain.StatusCompleted, SessionID: "s", ProviderSessionID: "p"}, true,
			[]string{"resume:Resume session", "open_terminal:Open terminal", "archive:Archive", "remove_worktree:Remove worktree"}},
		{"failed before the first hook", domain.Task{Status: domain.StatusFailed, SessionID: "s"}, false,
			[]string{"restart:Restart", "open_terminal:Open terminal", "archive:Archive"}},
		{"cancelled and archived", domain.Task{Status: domain.StatusCancelled, Archived: true}, false, []string{"restart:Restart"}},
		{"archived with a live worktree", domain.Task{Status: domain.StatusCompleted, Archived: true, ProviderSessionID: "p"}, true,
			[]string{"resume:Resume session", "remove_worktree:Remove worktree"}},
	}
	for _, c := range cases {
		if got := ids(Actions(c.task, c.wt, VerifyHidden)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
