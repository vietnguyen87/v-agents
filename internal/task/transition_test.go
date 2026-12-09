package task

import (
	"context"
	"errors"
	"slices"
	"testing"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/event"
)

// A failure while announcing a transition leaves nothing behind: no new status, no audit
// record, no event. The caller gets the error and the task keeps its last state.
func TestTransitionCommitsAllOrNothing(t *testing.T) {
	boom := errors.New("disk I/O error")
	for _, failing := range []string{"events.Append", "tasks.ApplyTransition"} {
		t.Run(failing, func(t *testing.T) {
			m := newTestManager(t)
			addHookTask(t, m, "x", domain.StatusWaitingForInput)
			worldOf(m).failNext(failing, boom)

			got, err := m.Cancel(context.Background(), "x", "tester")
			if !errors.Is(err, boom) {
				t.Fatalf("cancel error = %v, want %v", err, boom)
			}
			if got.Status != domain.StatusWaitingForInput {
				t.Fatalf("returned status %s, want the unchanged WAITING_FOR_INPUT", got.Status)
			}
			if s := worldOf(m).task("x").Status; s != domain.StatusWaitingForInput {
				t.Fatalf("stored status %s, want WAITING_FOR_INPUT", s)
			}
			if a := worldOf(m).auditsOf("task.transition"); len(a) != 0 {
				t.Fatalf("audit kept from a rolled-back transition: %+v", a)
			}
			if ev := worldOf(m).eventTypes("x"); len(ev) != 0 {
				t.Fatalf("events kept from a rolled-back transition: %v", ev)
			}
		})
	}
}

// The Inbox entry is projected in the transition's transaction: a projector failure rolls
// the status change back, and live subscribers never see the event.
func TestTransitionRollsBackWhenTheInboxProjectionFails(t *testing.T) {
	m := newTestManager(t)
	addHookTask(t, m, "p", domain.StatusRunning)
	boom := errors.New("inbox write failed")
	failing := true
	busOf(m).AddProjector(func(context.Context, domain.Event) error {
		if failing {
			return boom
		}
		return nil
	})
	sub := busOf(m).Subscribe()
	defer busOf(m).Unsubscribe(sub)

	stop(t, m, "p", map[string]any{"last_assistant_message": "done?"})
	if s := worldOf(m).task("p").Status; s != domain.StatusRunning {
		t.Fatalf("status %s after a failed projection, want RUNNING", s)
	}
	if len(sub.C) != 0 {
		t.Fatal("a rolled-back event reached a live subscriber")
	}

	// Once the store works again the next hook moves the task as usual.
	failing = false
	stop(t, m, "p", map[string]any{"last_assistant_message": "done?"})
	if s := worldOf(m).task("p").Status; s != domain.StatusWaitingForInput {
		t.Fatalf("status %s after recovery, want WAITING_FOR_INPUT", s)
	}
	if got := worldOf(m).eventTypes("p"); !slices.Equal(got, []string{event.TaskStatusChanged, event.AgentWaitingInput}) {
		t.Fatalf("events %v", got)
	}
}
