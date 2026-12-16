package task

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/security"
)

// startedTask creates and starts a task, returning it as stored and its pane name.
func startedTask(t *testing.T, m *Manager, title string) (domain.Task, string) {
	t.Helper()
	tk := createTask(t, m, title)
	got, err := m.Start(context.Background(), tk.ID, "tester")
	if err != nil {
		t.Fatal(err)
	}
	return got, paneOf(m, tk.ID)
}

func TestMonitorRecordsAnAgentThatExited(t *testing.T) {
	for _, c := range []struct {
		code   int
		status domain.TaskStatus
		reason string
		ev     string
	}{
		{0, domain.StatusCompleted, "agent exited normally", event.AgentCompleted},
		{2, domain.StatusFailed, "agent exited with code 2", event.AgentFailed},
	} {
		m := newTestManager(t)
		providersOf(m).byID["claude"].(*fakeProvider).usage = &agent.Usage{InputTokens: 10, OutputTokens: 4}
		tk, pane := startedTask(t, m, "x")
		runnerOf(m).exit(pane, c.code)

		m.Poll(context.Background())
		got := worldOf(m).task(tk.ID)
		if got.Status != c.status || got.StatusReason != c.reason || got.ExitCode == nil || *got.ExitCode != c.code || got.FinishedAt == nil {
			t.Fatalf("exit %d: task %+v", c.code, got)
		}
		if s := worldOf(m).session(tk.SessionID); s.State != domain.SessionExited {
			t.Fatalf("exit %d: session %s, want exited", c.code, s.State)
		}
		ev := worldOf(m).eventTypes(tk.ID)
		if !slices.Contains(ev, c.ev) || !slices.Contains(ev, event.UsageUpdated) {
			t.Fatalf("exit %d: events %v", c.code, ev)
		}
		if u := m.d.Usage.(*recUsage).runs; len(u) != 1 || !strings.HasSuffix(u[0], "10/4") {
			t.Fatalf("exit %d: usage %v", c.code, u)
		}
	}
}

func TestMonitorFailsATaskWhoseSessionVanished(t *testing.T) {
	m := newTestManager(t)
	tk, pane := startedTask(t, m, "x")
	rec, _, err := approvalsOf(m).Create(context.Background(), approval.Request{TaskID: tk.ID, Provider: "claude", Action: "Bash",
		ToolInput: map[string]any{"command": "ls"}})
	if err != nil {
		t.Fatal(err)
	}
	runnerOf(m).vanish(pane)

	m.Poll(context.Background())
	got := worldOf(m).task(tk.ID)
	if got.Status != domain.StatusFailed || got.StatusReason != "agent session lost: terminal session "+pane+" no longer exists" {
		t.Fatalf("task %+v", got)
	}
	if s := worldOf(m).session(tk.SessionID); s.State != domain.SessionLost || s.EndedAt == nil {
		t.Fatalf("session %+v", s)
	}
	if ev := worldOf(m).eventTypes(tk.ID); !slices.Contains(ev, event.SessionDisconnected) || !slices.Contains(ev, event.AgentFailed) {
		t.Fatalf("events %v", ev)
	}
	if s := worldOf(m).approval(rec.ID).Status; s != domain.ApprovalCancelled {
		t.Fatalf("approval %s, want cancelled", s)
	}
}

func TestRecoverReconcilesTasksAfterARestart(t *testing.T) {
	m := newTestManager(t)
	alive, _ := startedTask(t, m, "alive")
	done, donePane := startedTask(t, m, "done")
	lost, lostPane := startedTask(t, m, "lost")
	runnerOf(m).exit(donePane, 0)
	runnerOf(m).vanish(lostPane)
	queued := createTask(t, m, "queued")
	worldOf(m).editTask(queued.ID, func(t *domain.Task) { t.Status = domain.StatusQueued })
	approvalsOf(m).Create(context.Background(), approval.Request{TaskID: alive.ID, Provider: "claude", Action: "Bash"})

	rep := m.Recover(context.Background())
	if !slices.Equal(rep.Reattached, []string{alive.ID}) || !slices.Equal(rep.Finished, []string{done.ID}) ||
		!slices.Equal(rep.Unrecoverable, []string{lost.ID}) || rep.Queued != 1 || rep.ExpiredApprovals != 1 {
		t.Fatalf("report %+v", rep)
	}
	if got := worldOf(m).task(lost.ID); !strings.HasPrefix(got.StatusReason, "unrecoverable after daemon restart: ") {
		t.Fatalf("lost task reason %q", got.StatusReason)
	}
	if s := worldOf(m).task(queued.ID).Status; s != domain.StatusQueued {
		t.Fatalf("queued task %s: Recover must not start anything", s)
	}
}

// A provider startup question no hook can report moves the task to waiting for approval
// with an alert, and back to running once the screen moves on.
func TestMonitorAnnouncesAStartupPrompt(t *testing.T) {
	m := newTestManager(t, func(d *Deps, _ *Options) {
		d.Providers = newFakeProviders(&promptProvider{fakeProvider{id: "claude"}})
	})
	tk, pane := startedTask(t, m, "x")
	runnerOf(m).setScreen(pane, "Do you trust the files here?\nTrust this folder? (y/n)")

	m.Poll(context.Background())
	got := worldOf(m).task(tk.ID)
	if got.Status != domain.StatusWaitingForApproval || got.StatusReason != "waiting at a terminal prompt: Folder trust question" {
		t.Fatalf("at the prompt: %+v", got)
	}
	evs, _ := busOf(m).List(context.Background(), event.Query{TaskID: tk.ID, Types: []string{event.AgentPermission}})
	var p map[string]any
	if len(evs) != 1 || json.Unmarshal([]byte(evs[0].Payload), &p) != nil || p["terminal_prompt"] != "folder_trust" {
		t.Fatalf("permission events %+v", evs)
	}
	m.Poll(context.Background()) // still shown: announced once
	if evs, _ := busOf(m).List(context.Background(), event.Query{TaskID: tk.ID, Types: []string{event.AgentPermission}}); len(evs) != 1 {
		t.Fatalf("announced %d times", len(evs))
	}

	runnerOf(m).setScreen(pane, "Working…")
	m.Poll(context.Background())
	if got := worldOf(m).task(tk.ID); got.Status != domain.StatusRunning || got.StatusReason != "terminal prompt answered" {
		t.Fatalf("after the prompt: %+v", got)
	}
}

// The first hook proves the agent is past its startup screens: the watch ends.
func TestFirstHookEndsTheStartupPromptWatch(t *testing.T) {
	m := newTestManager(t, func(d *Deps, _ *Options) {
		d.Providers = newFakeProviders(&promptProvider{fakeProvider{id: "claude"}})
	})
	tk, pane := startedTask(t, m, "x")
	hookTokenFor(t, m, tk.ID)
	stop(t, m, tk.ID, map[string]any{})
	runnerOf(m).setScreen(pane, "Trust this folder?")
	m.Poll(context.Background())
	if s := worldOf(m).task(tk.ID).Status; s != domain.StatusWaitingForInput {
		t.Fatalf("status %s: a quoted prompt after the first hook must not count", s)
	}
}

// The monitor's poll loop ends with its ctx.
func TestRunStopsWithItsContext(t *testing.T) {
	m := newTestManager(t, func(_ *Deps, o *Options) { o.PollInterval = time.Millisecond })
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	time.Sleep(5 * time.Millisecond)
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return after its ctx ended")
	}
}

// hookTokenFor gives a started task the hook token the test helpers send.
func hookTokenFor(t *testing.T, m *Manager, id string) {
	t.Helper()
	worldOf(m).editTask(id, func(tk *domain.Task) { tk.HookTokenHash = security.HashSecret(testHookToken) })
}
