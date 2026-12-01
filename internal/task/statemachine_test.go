package task

import (
	"testing"

	s "personal-ai-workspace/internal/storage"
)

func TestLifecycleTransitions(t *testing.T) {
	allowed := [][2]s.TaskStatus{
		{s.StatusCreated, s.StatusRunning}, {s.StatusCreated, s.StatusQueued}, {s.StatusQueued, s.StatusRunning},
		{s.StatusRunning, s.StatusWaitingForApproval}, {s.StatusWaitingForApproval, s.StatusRunning},
		{s.StatusRunning, s.StatusWaitingForInput}, {s.StatusWaitingForInput, s.StatusRunning},
		{s.StatusRunning, s.StatusCompleted}, {s.StatusRunning, s.StatusFailed}, {s.StatusRunning, s.StatusCancelled},
		{s.StatusCompleted, s.StatusRunning}, // resume
	}
	for _, p := range allowed {
		if !CanTransition(p[0], p[1]) {
			t.Errorf("%s -> %s should be allowed", p[0], p[1])
		}
	}
	denied := [][2]s.TaskStatus{
		{s.StatusCreated, s.StatusCompleted}, {s.StatusQueued, s.StatusWaitingForInput}, {s.StatusCompleted, s.StatusFailed},
		{s.StatusCancelled, s.StatusCompleted}, {s.StatusFailed, s.StatusWaitingForApproval},
	}
	for _, p := range denied {
		if CanTransition(p[0], p[1]) {
			t.Errorf("%s -> %s should be denied", p[0], p[1])
		}
	}
}
