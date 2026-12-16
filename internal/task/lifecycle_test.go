package task

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/terminal"
)

// createTask stores a new interactive claude task working in a fresh folder.
func createTask(t *testing.T, m *Manager, title string) domain.Task {
	t.Helper()
	tk, err := m.Create(context.Background(), CreateRequest{Title: title, WorkingDir: t.TempDir(), Provider: "claude"}, "tester")
	if err != nil {
		t.Fatal(err)
	}
	return tk
}

// paneOf returns the terminal session name of the task's current agent session.
func paneOf(m *Manager, taskID string) string {
	w := worldOf(m)
	return w.session(w.task(taskID).SessionID).TmuxSession
}

// eventually waits up to 2 s for cond.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestStartLaunchesTheAgentInATerminalSession(t *testing.T) {
	m := newTestManager(t)
	tk := createTask(t, m, "Fix login")
	got, err := m.Start(context.Background(), tk.ID, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.StatusRunning || got.StatusReason != "agent started" || got.SessionID == "" ||
		got.StartedAt == nil || got.HookTokenHash == "" || got.ProviderSessionID != "" {
		t.Fatalf("started task %+v", got)
	}
	sess := worldOf(m).session(got.SessionID)
	if sess.State != domain.SessionActive || sess.TaskID != tk.ID || !strings.HasPrefix(sess.TmuxSession, "pa-test-") {
		t.Fatalf("session %+v", sess)
	}
	pane, ok := runnerOf(m).pane(sess.TmuxSession)
	if !ok || pane.dir != tk.WorkingDir || len(pane.argv) != 4 || pane.argv[1] != "run-agent" {
		t.Fatalf("pane %+v (exists %v)", pane, ok)
	}
	// The pane runs hostd with a private spec holding the agent's argv and hook credentials.
	raw, err := os.ReadFile(pane.argv[3])
	if err != nil {
		t.Fatal(err)
	}
	var spec terminal.LaunchSpec
	json.Unmarshal(raw, &spec)
	if !slices.Equal(spec.Argv, []string{"claude", "--task", tk.ID}) || spec.Env[agent.EnvTaskID] != tk.ID ||
		security.HashSecret(spec.Env[agent.EnvHookToken]) != got.HookTokenHash {
		t.Fatalf("spec %+v", spec)
	}
	want := []string{event.TaskCreated, event.TaskStatusChanged, event.AgentStarted}
	if ev := worldOf(m).eventTypes(tk.ID); !slices.Equal(ev, want) {
		t.Fatalf("events %v, want %v", ev, want)
	}
	if _, err := m.Start(context.Background(), tk.ID, "tester"); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("second start: %v", err)
	}
}

func TestStartQueuesWhenSlotsAreFullAndCancelFreesOne(t *testing.T) {
	closeDelay = 0
	defer func() { closeDelay = 3 * time.Second }()
	m := newTestManager(t, func(_ *Deps, o *Options) { o.MaxConcurrent = 1 })
	a, b := createTask(t, m, "first"), createTask(t, m, "second")
	m.Start(context.Background(), a.ID, "tester")
	got, err := m.Start(context.Background(), b.ID, "tester")
	if err != nil || got.Status != domain.StatusQueued || !strings.Contains(got.StatusReason, "max 1") {
		t.Fatalf("second task %+v, %v", got, err)
	}
	if _, err := m.Cancel(context.Background(), a.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	if s := worldOf(m).task(b.ID).Status; s != domain.StatusRunning {
		t.Fatalf("queued task after a slot freed: %s, want RUNNING", s)
	}
}

func TestStartRefusesAnUnavailableProvider(t *testing.T) {
	m := newTestManager(t)
	tk := createTask(t, m, "x")
	providersOf(m).unavailable["claude"] = "claude: command not found"
	if _, err := m.Start(context.Background(), tk.ID, "tester"); err == nil || !strings.Contains(err.Error(), "command not found") {
		t.Fatalf("start with a missing CLI: %v", err)
	}
	if s := worldOf(m).task(tk.ID).Status; s != domain.StatusCreated {
		t.Fatalf("status %s, want CREATED", s)
	}
}

// A launch that fails after its worktree was created fails the task but keeps the
// worktree and branch recorded, so a retry does not try to create the branch again.
func TestLaunchFailureKeepsTheWorktree(t *testing.T) {
	m := newTestManager(t)
	repo := t.TempDir()
	now := time.Now().UTC()
	worldOf(m).putTask(domain.Task{ID: "launchfail-1", Title: "wt", Provider: "claude", Category: "coding",
		Mode: agent.ModeInteractive, Isolation: "worktree", RepoPath: repo, WorkingDir: repo, Status: domain.StatusCreated,
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
	runnerOf(m).startErr = errors.New("tmux server exited")

	if _, err := m.Start(context.Background(), "launchfail-1", "tester"); err == nil {
		t.Fatal("launch should fail")
	}
	got := worldOf(m).task("launchfail-1")
	if got.Status != domain.StatusFailed || got.StatusReason != "launch failed: tmux server exited" ||
		got.WorktreePath != filepath.Join(repo+"-worktrees", "launchfail-1") || got.Branch != "agent/launchfa" || got.WorkingDir != got.WorktreePath {
		t.Fatalf("after the failed launch %+v", got)
	}
	if c := fakeWorkspaceOf(m).created; !slices.Equal(c, []string{"launchfail-1"}) {
		t.Fatalf("worktrees created %v", c)
	}
	for _, s := range worldOf(m).sessions {
		if s.State != domain.SessionEnded || s.EndedAt == nil {
			t.Fatalf("session of the failed launch: %+v", s)
		}
	}
	if ev := worldOf(m).eventTypes("launchfail-1"); !slices.Contains(ev, event.AgentFailed) {
		t.Fatalf("events %v lack agent.failed", ev)
	}
}

// finishedTask stores a COMPLETED task whose last agent session still exists, as after an
// interactive run the user marked done in another way.
func finishedTask(t *testing.T, m *Manager, id, providerSession string) domain.Task {
	t.Helper()
	now := time.Now().UTC()
	tk := domain.Task{ID: id, Title: "T " + id, Provider: "claude", Category: "coding", Mode: agent.ModeInteractive,
		Isolation: "auto", WorkingDir: t.TempDir(), Status: domain.StatusCompleted, SessionID: "old-" + id,
		ProviderSessionID: providerSession, StartedAt: &now, FinishedAt: &now, CreatedAt: now, UpdatedAt: now, LastActivityAt: now}
	worldOf(m).putTask(tk)
	worldOf(m).putSession(domain.AgentSession{ID: "old-" + id, TaskID: id, Provider: "claude", TmuxSession: "pane-" + id,
		State: domain.SessionExited, CreatedAt: now, UpdatedAt: now})
	runnerOf(m).Start("pane-"+id, tk.WorkingDir, []string{"claude"})
	return tk
}

func TestResumeContinuesTheProviderSession(t *testing.T) {
	m := newTestManager(t)
	prov := providersOf(m).byID["claude"].(*fakeProvider)
	finishedTask(t, m, "res-1", "conv-1")

	got, err := m.Resume(context.Background(), "res-1", "tester")
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.StatusRunning || got.StatusReason != "agent resumed session conv-1" ||
		got.ProviderSessionID != "conv-1" || got.SessionID == "old-res-1" || got.FinishedAt != nil {
		t.Fatalf("resumed task %+v", got)
	}
	if last := prov.launches[len(prov.launches)-1]; last.ResumeSessionID != "conv-1" || last.Prompt != "" {
		t.Fatalf("launch request %+v: want the session resumed without a new prompt", last)
	}
	if _, ok := runnerOf(m).pane("pane-res-1"); ok {
		t.Fatal("the old terminal session is still open")
	}
	if s := worldOf(m).session("old-res-1"); s.State != domain.SessionEnded {
		t.Fatalf("old session %s, want ended", s.State)
	}
}

func TestResumeWithoutAConversationStartsAgain(t *testing.T) {
	m := newTestManager(t)
	prov := providersOf(m).byID["claude"].(*fakeProvider)
	finishedTask(t, m, "res-2", "")
	got, err := m.Resume(context.Background(), "res-2", "tester")
	if err != nil {
		t.Fatal(err)
	}
	if got.StatusReason != "agent restarted in a new session (no earlier conversation to resume)" {
		t.Fatalf("reason %q", got.StatusReason)
	}
	if last := prov.launches[len(prov.launches)-1]; last.ResumeSessionID != "" || !strings.Contains(last.Prompt, "Task: T res-2") {
		t.Fatalf("launch request %+v: want a fresh prompt", last)
	}
}

func TestResumeRefusals(t *testing.T) {
	m := newTestManager(t, func(_ *Deps, o *Options) { o.MaxConcurrent = 1 })
	finishedTask(t, m, "nores", "conv")
	providersOf(m).byID["claude"].(*fakeProvider).resume = false
	if _, err := m.Resume(context.Background(), "nores", "tester"); !errors.Is(err, agent.ErrUnsupported) {
		t.Fatalf("provider without resume: %v", err)
	}
	providersOf(m).byID["claude"].(*fakeProvider).resume = true
	addHookTask(t, m, "busy", domain.StatusRunning)
	if _, err := m.Resume(context.Background(), "busy", "tester"); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("active task: %v", err)
	}
	if _, err := m.Resume(context.Background(), "nores", "tester"); err == nil || !strings.Contains(err.Error(), "slots are busy") {
		t.Fatalf("all slots busy: %v", err)
	}
}

// A task whose worktree folder was removed gets it back, at the same path, before the agent
// resumes in it.
func TestResumeRecreatesTheWorktreeFirst(t *testing.T) {
	m := newTestManager(t)
	tk := finishedTask(t, m, "res-wt", "conv")
	gone := filepath.Join(t.TempDir(), "worktree")
	removed := time.Now().UTC()
	worldOf(m).editTask(tk.ID, func(t *domain.Task) {
		t.RepoPath, t.WorktreePath, t.WorkingDir, t.Branch, t.WorktreeRemovedAt = filepath.Dir(gone), gone, gone, "agent/res-wt", &removed
	})
	if _, err := m.Resume(context.Background(), tk.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	if r := fakeWorkspaceOf(m).restored; !slices.Equal(r, []string{gone}) {
		t.Fatalf("restored %v", r)
	}
	if got := worldOf(m).task(tk.ID); got.WorktreeRemovedAt != nil || got.Status != domain.StatusRunning {
		t.Fatalf("after resume %+v", got)
	}
	if a := worldOf(m).auditsOf("worktree.restore"); len(a) != 1 {
		t.Fatalf("restore audit %+v", a)
	}
}

func TestCancelStopsTheAgentAndItsApprovals(t *testing.T) {
	closeDelay = 0
	defer func() { closeDelay = 3 * time.Second }()
	m := newTestManager(t)
	tk := createTask(t, m, "x")
	m.Start(context.Background(), tk.ID, "tester")
	pane := paneOf(m, tk.ID)
	rec, wait, err := approvalsOf(m).Create(context.Background(), approval.Request{TaskID: tk.ID, Provider: "claude", Action: "Bash",
		ToolInput: map[string]any{"command": "ls"}})
	if err != nil {
		t.Fatal(err)
	}

	got, err := m.Cancel(context.Background(), tk.ID, "tester")
	if err != nil || got.Status != domain.StatusCancelled || got.FinishedAt == nil {
		t.Fatalf("cancel: %+v %v", got, err)
	}
	if d, ok := <-wait; ok {
		t.Fatalf("the waiting hook got %+v instead of a closed channel", d)
	}
	if s := worldOf(m).approval(rec.ID).Status; s != domain.ApprovalCancelled {
		t.Fatalf("approval %s, want cancelled", s)
	}
	eventually(t, "the session to close", func() bool {
		_, open := runnerOf(m).pane(pane)
		return !open && worldOf(m).session(got.SessionID).State == domain.SessionEnded
	})
	if !slices.Contains(runnerOf(m).killed, pane) {
		t.Fatal("pane not killed")
	}
	if _, err := m.Cancel(context.Background(), tk.ID, "tester"); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("second cancel: %v", err)
	}
}

func TestCompleteNeedsATaskWaitingForInput(t *testing.T) {
	m := newTestManager(t)
	addHookTask(t, m, "run", domain.StatusRunning)
	if _, err := m.Complete(context.Background(), "run", "tester"); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("complete a running task: %v", err)
	}
	addHookTask(t, m, "wait", domain.StatusWaitingForInput)
	if got, err := m.Complete(context.Background(), "wait", "tester"); err != nil || got.Status != domain.StatusCompleted {
		t.Fatalf("complete: %+v %v", got, err)
	}
}

func TestSendInputAndOutput(t *testing.T) {
	m := newTestManager(t)
	tk := createTask(t, m, "x")
	got, _ := m.Start(context.Background(), tk.ID, "tester")
	pane := paneOf(m, tk.ID)
	if err := m.SendInput(context.Background(), got.SessionID, "", []string{"C-c", "Enter"}, "tester"); err != nil {
		t.Fatal(err)
	}
	if err := m.SendInput(context.Background(), got.SessionID, "", []string{"rm -rf"}, "tester"); err == nil {
		t.Fatal("a key name outside the allowed set was sent")
	}
	if p, _ := runnerOf(m).pane(pane); !slices.Equal(p.input, []string{"key:C-c", "key:Enter"}) {
		t.Fatalf("input %v", p.input)
	}
	runnerOf(m).setScreen(pane, "hello")
	if out, live, err := m.Output(context.Background(), got.SessionID, 10, false); err != nil || !live || out != "hello" {
		t.Fatalf("live output %q %v %v", out, live, err)
	}
	// Once the session is gone, the saved final screen is shown.
	sess := worldOf(m).session(got.SessionID)
	os.WriteFile(screenPath(sess), []byte("line1\nline2\nfinal\n"), 0o600)
	runnerOf(m).vanish(pane)
	if out, live, err := m.Output(context.Background(), got.SessionID, 2, false); err != nil || live || out != "final\n" {
		t.Fatalf("saved output %q %v %v", out, live, err)
	}
	if err := m.SendInput(context.Background(), got.SessionID, "x", nil, "tester"); err == nil {
		t.Fatal("input accepted by a session that is gone")
	}
}

func TestQueriesAndCounts(t *testing.T) {
	m := newTestManager(t)
	a := createTask(t, m, "a")
	createTask(t, m, "b")
	m.Start(context.Background(), a.ID, "tester")
	if n := m.RunningTaskCount(); n != 1 {
		t.Fatalf("running %d", n)
	}
	if c := m.Counts(context.Background()); c[domain.StatusRunning] != 1 || c[domain.StatusCreated] != 1 {
		t.Fatalf("counts %v", c)
	}
	if n := m.ActiveSessionCount(); n != 1 {
		t.Fatalf("active sessions %d", n)
	}
	if got, err := m.FindByPrefix(context.Background(), a.ID[:8]); err != nil || got.ID != a.ID {
		t.Fatalf("prefix: %+v %v", got, err)
	}
	if _, err := m.FindByPrefix(context.Background(), "short"); err == nil {
		t.Fatal("a short prefix was accepted")
	}
	if ts, _ := m.List(context.Background(), ListFilter{ActiveOnly: true}); len(ts) != 1 || ts[0].ID != a.ID {
		t.Fatalf("active list %v", ts)
	}
	if byID, _ := m.ByIDs(context.Background(), []string{a.ID, "nope"}); len(byID) != 1 {
		t.Fatalf("by ids %v", byID)
	}
	live, err := m.LiveSession(context.Background(), worldOf(m).task(a.ID).SessionID)
	if err != nil || !live.Alive || live.AttachCommand == "" {
		t.Fatalf("live session %+v %v", live, err)
	}
	if ss, _ := m.Sessions(context.Background(), true); len(ss) != 1 {
		t.Fatalf("sessions %v", ss)
	}
	if _, err := m.Get(context.Background(), "missing"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing task: %v", err)
	}
}
