package domain

import (
	"errors"
	"testing"
	"time"
)

var allStatuses = []TaskStatus{StatusCreated, StatusQueued, StatusRunning, StatusWaitingForInput,
	StatusWaitingForApproval, StatusCompleted, StatusFailed, StatusCancelled}

// TestTransitionMatrix checks every from -> to pair against the lifecycle table.
func TestTransitionMatrix(t *testing.T) {
	allowed := map[[2]TaskStatus]bool{}
	add := func(from TaskStatus, tos ...TaskStatus) {
		for _, to := range tos {
			allowed[[2]TaskStatus{from, to}] = true
		}
	}
	add(StatusCreated, StatusQueued, StatusRunning, StatusCancelled, StatusFailed)
	add(StatusQueued, StatusRunning, StatusCancelled, StatusFailed)
	add(StatusRunning, StatusWaitingForInput, StatusWaitingForApproval, StatusCompleted, StatusFailed, StatusCancelled)
	add(StatusWaitingForInput, StatusRunning, StatusWaitingForApproval, StatusCompleted, StatusFailed, StatusCancelled)
	add(StatusWaitingForApproval, StatusRunning, StatusWaitingForInput, StatusCompleted, StatusFailed, StatusCancelled)
	add(StatusCompleted, StatusRunning) // resume
	add(StatusFailed, StatusRunning)
	add(StatusCancelled, StatusRunning)

	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, from := range allStatuses {
		for _, to := range allStatuses {
			tr, err := Task{ID: "t", Status: from}.TransitionTo(to, "why", now)
			want := allowed[[2]TaskStatus{from, to}] || from == to
			if (err == nil) != want {
				t.Errorf("%s -> %s: err = %v, want allowed = %v", from, to, err, want)
				continue
			}
			if err != nil {
				if !errors.Is(err, ErrInvalidState) || err.Error() != ErrInvalidState.Error()+": "+string(from)+" -> "+string(to) {
					t.Errorf("%s -> %s: error %q", from, to, err)
				}
				continue
			}
			if tr.From != from || tr.To != to || tr.Reason != "why" || !tr.At.Equal(now) {
				t.Errorf("%s -> %s: transition %+v", from, to, tr)
			}
			if (tr.Finished != nil) != to.Terminal() || tr.Finished != nil && !tr.Finished.Equal(now) {
				t.Errorf("%s -> %s: finished = %v", from, to, tr.Finished)
			}
		}
	}
}

func TestStatusClasses(t *testing.T) {
	for _, s := range allStatuses {
		terminal := s == StatusCompleted || s == StatusFailed || s == StatusCancelled
		active := s == StatusRunning || s == StatusWaitingForInput || s == StatusWaitingForApproval
		if s.Terminal() != terminal || s.Active() != active {
			t.Errorf("%s: terminal %v active %v", s, s.Terminal(), s.Active())
		}
	}
}
