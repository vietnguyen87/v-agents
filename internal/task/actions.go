package task

import "github.com/vietnguyen87/v-agents/internal/domain"

// Actions are the buttons a task sheet offers for t, in display order. worktreeLive: the
// task has a worktree hostd has not removed. Resume and Restart both call POST /resume:
// Resume when the provider session can be continued, Restart (a new session) otherwise.
func Actions(t domain.Task, worktreeLive bool) []domain.Action {
	ended := t.Status.Terminal()
	var out []domain.Action
	add := func(ok bool, id, label string) {
		if ok {
			out = append(out, domain.Action{ID: id, Label: label})
		}
	}
	add(t.Status == domain.StatusCreated, "start", "Start")
	add(t.Status == domain.StatusWaitingForInput, "complete", "Mark done")
	add(!ended, "cancel", "Cancel")
	add(ended && t.ProviderSessionID != "", "resume", "Resume session")
	add(ended && t.ProviderSessionID == "", "restart", "Restart")
	add(t.SessionID != "", "open_terminal", "Open terminal")
	add(ended && !t.Archived, "archive", "Archive")
	add(ended && worktreeLive, "remove_worktree", "Remove worktree")
	return out
}
