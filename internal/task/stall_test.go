package task

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

const testStallAfter = 5 * time.Minute

// newStallManager builds a test manager with a settable clock and the quiet alert on.
func newStallManager(t *testing.T) (*Manager, *testClock) {
	t.Helper()
	clk := &testClock{t: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)}
	m := newTestManager(t, func(d *Deps, o *Options) { d.Now, o.StallAfter = clk.Now, testStallAfter })
	return m, clk
}

// stalledEvents returns the task's quiet alerts.
func stalledEvents(t *testing.T, m *Manager, id string) []domain.Event {
	t.Helper()
	evs, err := busOf(m).List(context.Background(), event.Query{TaskID: id, Types: []string{event.AgentStalled}})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

// polls runs n monitor polls one poll interval apart.
func polls(m *Manager, clk *testClock, n int) {
	for range n {
		clk.Advance(2 * time.Second)
		m.Poll(context.Background())
	}
}

// A running task with no hook for the set time and the same screen at two captures one
// poll apart gets one alert, with the minutes and no screen text; its state stays.
func TestQuietTaskWithAnUnchangedScreenIsAlertedOnce(t *testing.T) {
	m, clk := newStallManager(t)
	tk, pane := startedTask(t, m, "build my-app")
	runnerOf(m).setScreen(pane, "API Error: secret-screen-text")

	clk.Advance(testStallAfter - 10*time.Second)
	polls(m, clk, 3)
	if n := len(stalledEvents(t, m, tk.ID)); n != 0 {
		t.Fatalf("%d alerts before the quiet time was up", n)
	}
	clk.Advance(10 * time.Second)
	m.Poll(context.Background()) // first capture: nothing to compare with yet
	if n := len(stalledEvents(t, m, tk.ID)); n != 0 {
		t.Fatalf("%d alerts after one capture", n)
	}
	polls(m, clk, 1)
	evs := stalledEvents(t, m, tk.ID)
	if len(evs) != 1 {
		t.Fatalf("%d alerts, want 1", len(evs))
	}
	e := evs[0]
	if e.Message != "build my-app: No activity for 5 min" || e.Severity != event.SevWarning || e.SessionID != tk.SessionID {
		t.Fatalf("alert %+v", e)
	}
	if p := payloadOf(t, e); len(p) != 1 || p["quiet_minutes"] != float64(5) {
		t.Fatalf("payload %v", p)
	}
	if strings.Contains(e.Message+e.Payload, "secret-screen-text") {
		t.Fatal("the screen text left in the alert")
	}
	if got := worldOf(m).task(tk.ID); got.Status != domain.StatusRunning {
		t.Fatalf("status %s: the alert must not change the task's state", got.Status)
	}

	polls(m, clk, 5) // still quiet: not repeated
	clk.Advance(time.Hour)
	polls(m, clk, 2)
	if n := len(stalledEvents(t, m, tk.ID)); n != 1 {
		t.Fatalf("%d alerts while the task stayed quiet, want 1", n)
	}
}

// A screen that changes at every poll (an agent printing output without hooks) is not quiet.
func TestChangingScreenIsNotAlerted(t *testing.T) {
	m, clk := newStallManager(t)
	tk, pane := startedTask(t, m, "x")
	clk.Advance(testStallAfter)
	for i := range 20 {
		runnerOf(m).setScreen(pane, strings.Repeat("working ", i+1))
		polls(m, clk, 1)
	}
	if n := len(stalledEvents(t, m, tk.ID)); n != 0 {
		t.Fatalf("%d alerts for a changing screen", n)
	}
}

// A new hook arms the alert again: the next quiet spell is alerted once more.
func TestHookArmsTheQuietAlertAgain(t *testing.T) {
	m, clk := newStallManager(t)
	tk, _ := startedTask(t, m, "x")
	hookTokenFor(t, m, tk.ID)
	clk.Advance(testStallAfter)
	polls(m, clk, 2)
	if n := len(stalledEvents(t, m, tk.ID)); n != 1 {
		t.Fatalf("first spell: %d alerts", n)
	}

	if _, err := m.HandleHook(context.Background(), "claude", "SessionStart", tk.ID, testHookToken, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	clk.Advance(testStallAfter - time.Minute)
	polls(m, clk, 3)
	if n := len(stalledEvents(t, m, tk.ID)); n != 1 {
		t.Fatalf("%d alerts within the quiet time after a hook", n)
	}
	clk.Advance(time.Minute)
	polls(m, clk, 2)
	if n := len(stalledEvents(t, m, tk.ID)); n != 2 {
		t.Fatalf("second spell: %d alerts, want 2 in all", n)
	}
}

// A changed screen arms the alert again; the screen must then stay the same for the quiet
// time before the next alert.
func TestChangedScreenArmsTheQuietAlertAgain(t *testing.T) {
	m, clk := newStallManager(t)
	tk, pane := startedTask(t, m, "x")
	runnerOf(m).setScreen(pane, "first")
	clk.Advance(testStallAfter)
	polls(m, clk, 2)
	if n := len(stalledEvents(t, m, tk.ID)); n != 1 {
		t.Fatalf("first spell: %d alerts", n)
	}

	runnerOf(m).setScreen(pane, "second")
	polls(m, clk, 3)
	clk.Advance(testStallAfter - 30*time.Second)
	polls(m, clk, 1)
	if n := len(stalledEvents(t, m, tk.ID)); n != 1 {
		t.Fatalf("%d alerts before the new screen stayed for the quiet time", n)
	}
	clk.Advance(30 * time.Second)
	polls(m, clk, 1)
	if n := len(stalledEvents(t, m, tk.ID)); n != 2 {
		t.Fatalf("second spell: %d alerts, want 2 in all", n)
	}
}

// Tasks waiting for the user, headless tasks and a switched-off setting get no alert.
func TestQuietAlertSkipsTasksItIsNotFor(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*domain.Task)
		off  bool
	}{
		{"waiting for input", func(t *domain.Task) { t.Status = domain.StatusWaitingForInput }, false},
		{"waiting for approval", func(t *domain.Task) { t.Status = domain.StatusWaitingForApproval }, false},
		{"headless", func(t *domain.Task) { t.Mode = agent.ModeHeadless }, false},
		{"setting 0", func(*domain.Task) {}, true},
	} {
		m, clk := newStallManager(t)
		if c.off {
			m.opt.StallAfter = 0
		}
		tk, _ := startedTask(t, m, "x")
		worldOf(m).editTask(tk.ID, c.edit)
		clk.Advance(time.Hour)
		polls(m, clk, 4)
		if n := len(stalledEvents(t, m, tk.ID)); n != 0 {
			t.Fatalf("%s: %d alerts", c.name, n)
		}
	}
}

// A task that was active just before hostd restarted is given the whole quiet time again,
// counted from the restart: hooks it sent while hostd was down were lost.
func TestQuietAlertAfterARestartWaitsTheWholeTime(t *testing.T) {
	m, clk := newStallManager(t)
	tk, _ := startedTask(t, m, "x")
	clk.Advance(20 * time.Minute) // hostd down; the task's last stored activity is now old

	restarted := NewManager(m.d, m.opt)
	if rep := restarted.Recover(context.Background()); len(rep.Reattached) != 1 {
		t.Fatalf("recovery %+v", rep)
	}
	polls(restarted, clk, 3)
	clk.Advance(testStallAfter - 30*time.Second)
	polls(restarted, clk, 3)
	if n := len(stalledEvents(t, restarted, tk.ID)); n != 0 {
		t.Fatalf("%d alerts within the quiet time after a restart", n)
	}
	clk.Advance(30 * time.Second)
	polls(restarted, clk, 2)
	if n := len(stalledEvents(t, restarted, tk.ID)); n != 1 {
		t.Fatalf("%d alerts once quiet for the whole time after the restart, want 1", n)
	}
}
