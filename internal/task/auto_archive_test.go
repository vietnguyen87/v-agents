package task

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

const autoArchiveDays = 7 * 24 * time.Hour

// newAutoArchiveManager is a worktree manager with auto-archive after 7 days.
func newAutoArchiveManager(t *testing.T) (*Manager, string) {
	t.Helper()
	repo := ignoredRepo(t, ".env\n")
	m, _, _ := newWorktreeManager(t, repo)
	m.opt.AutoArchiveAfter = autoArchiveDays
	return m, repo
}

// idle makes the task's last activity older than the auto-archive delay.
func idle(m *Manager, id string) {
	worldOf(m).editTask(id, func(t *domain.Task) { t.LastActivityAt = time.Now().Add(-autoArchiveDays - time.Hour) })
}

// doneTask stores a COMPLETED task without a worktree.
func doneTask(m *Manager, id string) {
	now := time.Now().UTC()
	worldOf(m).putTask(domain.Task{ID: id, Title: "T " + id, Provider: "mock", Category: "coding", Mode: "interactive",
		Status: domain.StatusCompleted, CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
}

func TestAutoArchiveRemovesACleanIdleWorktree(t *testing.T) {
	m, repo := newAutoArchiveManager(t)
	tk := finishedWorktreeTask(t, m, "auto0001-clean", repo)
	idle(m, tk.ID)
	m.monitor.autoArchive(context.Background())

	got := worldOf(m).task(tk.ID)
	if !got.Archived || got.WorktreeRemovedAt == nil {
		t.Fatalf("task %+v, want archived with its worktree removed", got)
	}
	if _, err := os.Stat(tk.WorktreePath); !os.IsNotExist(err) {
		t.Fatal("worktree folder still there")
	}
	if a := worldOf(m).auditsOf("task.archive"); len(a) != 1 || a[0].Actor != "system" {
		t.Fatalf("audit %+v, want one task.archive by system", a)
	}
}

// Every reason to keep a task as it is: the round touches nothing, stores no event and
// leaves no Inbox entry.
func TestAutoArchiveLeavesTasksItMustNotTouch(t *testing.T) {
	m, repo := newAutoArchiveManager(t)
	ctx := context.Background()

	blocked := finishedWorktreeTask(t, m, "auto0001-blocked", repo) // uncommitted file: a blocker
	os.WriteFile(filepath.Join(blocked.WorktreePath, "notes.md"), []byte("only here\n"), 0o600)
	idle(m, blocked.ID)

	loss := finishedWorktreeTask(t, m, "auto0002-loss", repo) // ignored file only here: a loss
	os.MkdirAll(filepath.Join(loss.WorktreePath, "plans"), 0o700)
	os.WriteFile(filepath.Join(loss.WorktreePath, "plans", "r.md"), []byte("report\n"), 0o600)
	idle(m, loss.ID)

	recent := finishedWorktreeTask(t, m, "auto0003-recent", repo)

	doneTask(m, "auto0004-approval")
	idle(m, "auto0004-approval")
	if _, _, err := approvalsOf(m).Create(ctx, approval.Request{TaskID: "auto0004-approval", Provider: "mock", Action: "Bash",
		ToolInput: map[string]any{"command": "ls"}}); err != nil {
		t.Fatal(err)
	}

	addHookTask(t, m, "auto0005-waiting", domain.StatusWaitingForInput)
	idle(m, "auto0005-waiting")

	ids := []string{blocked.ID, loss.ID, recent.ID, "auto0004-approval", "auto0005-waiting"}
	events := map[string][]string{}
	for _, id := range ids {
		events[id] = worldOf(m).eventTypes(id)
	}
	m.monitor.autoArchive(ctx)

	for _, id := range ids {
		got := worldOf(m).task(id)
		if got.Archived || got.WorktreeRemovedAt != nil {
			t.Errorf("%s: archived %v, worktree removed %v; want it untouched", id, got.Archived, got.WorktreeRemovedAt)
		}
		if ev := worldOf(m).eventTypes(id); !slices.Equal(ev, events[id]) {
			t.Errorf("%s: events %v, want %v", id, ev, events[id])
		}
	}
	for _, f := range []string{filepath.Join(blocked.WorktreePath, "notes.md"), filepath.Join(loss.WorktreePath, "plans", "r.md")} {
		if _, err := os.Stat(f); err != nil {
			t.Fatalf("%s is gone", f)
		}
	}
	if a := worldOf(m).auditsOf("task.archive"); len(a) != 0 {
		t.Fatalf("audit %+v, want none", a)
	}
}

func TestAutoArchiveHidesAnIdleTaskWithoutWorktree(t *testing.T) {
	m, _ := newAutoArchiveManager(t)
	doneTask(m, "auto0006-plain")
	idle(m, "auto0006-plain")
	m.monitor.autoArchive(context.Background())
	if !worldOf(m).task("auto0006-plain").Archived {
		t.Fatal("idle task without worktree not archived")
	}
}

func TestAutoArchiveOffDoesNothing(t *testing.T) {
	m, _ := newAutoArchiveManager(t)
	m.opt.AutoArchiveAfter = 0
	doneTask(m, "auto0007-off")
	idle(m, "auto0007-off")
	m.monitor.autoArchive(context.Background())
	if worldOf(m).task("auto0007-off").Archived {
		t.Fatal("archived although auto-archive is off")
	}
}

// One round handles at most autoArchiveBatch tasks, least recently active first.
func TestAutoArchiveCapsARound(t *testing.T) {
	m, _ := newAutoArchiveManager(t)
	n := autoArchiveBatch + 1
	for i := range n {
		id := fmt.Sprintf("auto-batch-%02d", i)
		doneTask(m, id)
		worldOf(m).editTask(id, func(t *domain.Task) {
			t.LastActivityAt = time.Now().Add(-autoArchiveDays - time.Duration(n-i)*time.Hour) // 00 is the oldest
		})
	}
	m.monitor.autoArchive(context.Background())
	if a := worldOf(m).auditsOf("task.archive"); len(a) != autoArchiveBatch {
		t.Fatalf("archived %d in one round, want %d", len(a), autoArchiveBatch)
	}
	if worldOf(m).task(fmt.Sprintf("auto-batch-%02d", n-1)).Archived {
		t.Fatal("the most recently active task should wait for the next round")
	}
	m.monitor.autoArchive(context.Background())
	if !worldOf(m).task(fmt.Sprintf("auto-batch-%02d", n-1)).Archived {
		t.Fatal("next round did not archive the rest")
	}
}

// Tasks that must stay do not use up a round: one that may go behind a full batch of them
// is still archived.
func TestAutoArchiveLooksPastTasksThatMustStay(t *testing.T) {
	m, _ := newAutoArchiveManager(t)
	ctx := context.Background()
	for i := range autoArchiveBatch + 1 {
		id := fmt.Sprintf("auto-stay-%02d", i)
		doneTask(m, id)
		worldOf(m).editTask(id, func(t *domain.Task) { t.LastActivityAt = time.Now().Add(-2 * autoArchiveDays) })
		if _, _, err := approvalsOf(m).Create(ctx, approval.Request{TaskID: id, Provider: "mock", Action: "Bash",
			ToolInput: map[string]any{"command": "ls"}}); err != nil {
			t.Fatal(err)
		}
	}
	doneTask(m, "auto-go")
	idle(m, "auto-go") // more recent than every task that must stay
	m.monitor.autoArchive(ctx)
	if !worldOf(m).task("auto-go").Archived {
		t.Fatal("a task behind a full round of tasks that must stay was not archived")
	}
	if a := worldOf(m).auditsOf("task.archive"); len(a) != 1 {
		t.Fatalf("archived %d, want only auto-go", len(a))
	}
}

func TestAutoArchiveSkipsABusyWorktree(t *testing.T) {
	m, repo := newAutoArchiveManager(t)
	tk := finishedWorktreeTask(t, m, "auto0008-busy", repo)
	idle(m, tk.ID)
	m.mu.Lock()
	err := m.claimWorktreeLocked(tk.ID) // e.g. a removal the user started from the phone
	m.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	m.monitor.autoArchive(context.Background())
	if got := worldOf(m).task(tk.ID); got.Archived || got.WorktreeRemovedAt != nil {
		t.Fatalf("busy worktree task %+v, want untouched", got)
	}
}

// Run starts the hourly round, and does not return before the round has stopped.
func TestRunArchivesOnItsTickerAndStopsWithIt(t *testing.T) {
	defer func(d time.Duration) { autoArchiveEvery = d }(autoArchiveEvery)
	autoArchiveEvery = 10 * time.Millisecond
	m, _ := newAutoArchiveManager(t)
	doneTask(m, "auto0009-run")
	idle(m, "auto0009-run")
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { m.Run(ctx); close(stopped) }()
	eventually(t, "the round to archive the task", func() bool { return worldOf(m).task("auto0009-run").Archived })
	cancel()
	select {
	case <-stopped:
	case <-time.After(2 * time.Second):
		t.Fatal("Run did not return after its context ended")
	}
}
