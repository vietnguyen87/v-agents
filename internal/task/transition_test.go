package task

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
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

// failProjection makes the bus's projection fail for events of the given types while the
// returned switch is on, as an Inbox write failure would.
func failProjection(m *Manager, types ...string) *bool {
	on := true
	busOf(m).AddProjector(func(_ context.Context, ev domain.Event) error {
		if on && (len(types) == 0 || slices.Contains(types, ev.Type)) {
			return errors.New("inbox write failed")
		}
		return nil
	})
	return &on
}

// The notice that announces a transition (here agent.waiting_for_input, which the Inbox
// turns into an entry and a push) commits with it: when its projection fails the status
// change rolls back too, and live subscribers see nothing.
func TestTransitionRollsBackWithItsNotice(t *testing.T) {
	m := newTestManager(t)
	addHookTask(t, m, "p", domain.StatusRunning)
	on := failProjection(m, event.AgentWaitingInput)
	sub := busOf(m).Subscribe()
	defer busOf(m).Unsubscribe(sub)

	stop(t, m, "p", map[string]any{"last_assistant_message": "done?"})
	if s := worldOf(m).task("p").Status; s != domain.StatusRunning {
		t.Fatalf("status %s after a failed projection, want RUNNING", s)
	}
	if ev := worldOf(m).eventTypes("p"); len(ev) != 0 || len(sub.C) != 0 {
		t.Fatalf("rolled-back events stored %v or delivered (%d)", ev, len(sub.C))
	}

	// Once the store works again the next hook moves the task as usual.
	*on = false
	stop(t, m, "p", map[string]any{"last_assistant_message": "done?"})
	if s := worldOf(m).task("p").Status; s != domain.StatusWaitingForInput {
		t.Fatalf("status %s after recovery, want WAITING_FOR_INPUT", s)
	}
	if got := worldOf(m).eventTypes("p"); !slices.Equal(got, []string{event.TaskStatusChanged, event.AgentWaitingInput}) {
		t.Fatalf("events %v", got)
	}
}

// An exit that cannot be stored is retried by the next poll without alerting the phone
// twice: the alert exists only once the transition is stored.
func TestExitAlertIsNotRepeatedWhileItCannotBeStored(t *testing.T) {
	m := newTestManager(t)
	tk, pane := startedTask(t, m, "x")
	on := failProjection(m, event.AgentCompleted)
	runnerOf(m).exit(pane, 0)
	m.Poll(context.Background())
	m.Poll(context.Background())
	if s := worldOf(m).task(tk.ID).Status; s != domain.StatusRunning {
		t.Fatalf("status %s while the exit cannot be stored, want RUNNING", s)
	}
	*on = false
	m.Poll(context.Background())
	var completed int
	for _, e := range worldOf(m).eventTypes(tk.ID) {
		if e == event.AgentCompleted {
			completed++
		}
	}
	if s := worldOf(m).task(tk.ID).Status; s != domain.StatusCompleted || completed != 1 {
		t.Fatalf("status %s with %d agent.completed events, want COMPLETED and 1", s, completed)
	}
}

// A launch whose RUNNING transition cannot be stored stops the agent it started: the task
// does not know that session, so nothing would ever watch or close it.
func TestLaunchThatCannotBeStoredStopsItsAgent(t *testing.T) {
	m := newTestManager(t)
	tk := createTask(t, m, "x")
	worldOf(m).failNext("events.Append", errors.New("disk I/O error"))

	if _, err := m.Start(context.Background(), tk.ID, "tester"); err == nil {
		t.Fatal("start should report the failure")
	}
	if names, _ := runnerOf(m).List(""); len(names) != 0 || len(runnerOf(m).killed) != 1 {
		t.Fatalf("live panes %v, killed %v: want the started agent stopped", names, runnerOf(m).killed)
	}
	for _, s := range worldOf(m).sessions {
		if s.State != domain.SessionEnded {
			t.Fatalf("session %+v, want ended", s)
		}
	}
	if got := worldOf(m).task(tk.ID); got.Status != domain.StatusFailed || got.SessionID != "" {
		t.Fatalf("task %+v, want FAILED without a session", got)
	}
}

// A queued task whose launch cannot be stored stays queued and is tried once per poll,
// not again and again while the lock is held.
func TestScheduleTriesAQueuedTaskOncePerPoll(t *testing.T) {
	m := newTestManager(t, func(_ *Deps, o *Options) { o.MaxConcurrent = 1 })
	tk := createTask(t, m, "queued")
	worldOf(m).editTask(tk.ID, func(t *domain.Task) { t.Status = domain.StatusQueued })
	on := failProjection(m)

	m.Poll(context.Background())
	if n := len(runnerOf(m).killed); n != 1 {
		t.Fatalf("%d agents started and stopped in one poll, want 1", n)
	}
	if names, _ := runnerOf(m).List(""); len(names) != 0 || worldOf(m).task(tk.ID).Status != domain.StatusQueued {
		t.Fatalf("live panes %v, status %s: want none and QUEUED", names, worldOf(m).task(tk.ID).Status)
	}
	*on = false
	m.Poll(context.Background())
	if s := worldOf(m).task(tk.ID).Status; s != domain.StatusRunning {
		t.Fatalf("status %s once the store works, want RUNNING", s)
	}
}
