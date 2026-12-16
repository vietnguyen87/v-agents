package task

import (
	"context"
	"errors"
	"testing"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// errLocked stands in for a store failure that is not "no such task".
var errLocked = errors.New("database is locked")

func TestGetTellsAMissingTaskFromAStoreFailure(t *testing.T) {
	m := newTestManager(t)
	tk := createTask(t, m, "x")
	if _, err := m.Get(context.Background(), "nope"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing task: %v, want ErrNotFound", err)
	}
	worldOf(m).failNext("tasks.Get", errLocked)
	if _, err := m.Get(context.Background(), tk.ID); !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNotFound) {
		t.Fatalf("store failure: %v, want ErrUnavailable", err)
	}
	if _, err := m.Get(context.Background(), tk.ID); err != nil {
		t.Fatalf("after the failure: %v", err)
	}
}

func TestStartDoesNotLaunchOnAnUnknownActiveCount(t *testing.T) {
	m := newTestManager(t)
	tk := createTask(t, m, "x")
	worldOf(m).failNext("tasks.CountActive", errLocked)
	if _, err := m.Start(context.Background(), tk.ID, "tester"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("start: %v, want ErrUnavailable", err)
	}
	if got := worldOf(m).task(tk.ID); got.Status != domain.StatusCreated || got.SessionID != "" {
		t.Fatalf("task %s with session %q, want CREATED and no session", got.Status, got.SessionID)
	}
	if a := worldOf(m).auditsOf("task.start"); len(a) != 0 {
		t.Fatalf("start audited although nothing started: %+v", a)
	}
	if _, err := m.Start(context.Background(), tk.ID, "tester"); err != nil {
		t.Fatalf("retry: %v", err)
	}
}

func TestResumeDoesNotLaunchOnAnUnknownActiveCount(t *testing.T) {
	m := newTestManager(t)
	finishedTask(t, m, "res-x", "conv")
	worldOf(m).failNext("tasks.CountActive", errLocked)
	if _, err := m.Resume(context.Background(), "res-x", "tester"); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("resume: %v, want ErrUnavailable", err)
	}
	if got := worldOf(m).task("res-x"); got.Status != domain.StatusCompleted || got.SessionID != "old-res-x" {
		t.Fatalf("task %s in session %q, want it untouched", got.Status, got.SessionID)
	}
}

func TestScheduleWaitsForAReadableActiveCount(t *testing.T) {
	m := newTestManager(t, func(_ *Deps, o *Options) { o.MaxConcurrent = 1 })
	tk := createTask(t, m, "queued")
	worldOf(m).editTask(tk.ID, func(t *domain.Task) { t.Status = domain.StatusQueued })
	worldOf(m).failNext("tasks.CountActive", errLocked)
	m.monitor.schedule(context.Background())
	if s := worldOf(m).task(tk.ID).Status; s != domain.StatusQueued {
		t.Fatalf("status %s, want QUEUED while the count is unknown", s)
	}
	m.monitor.schedule(context.Background()) // the next poll
	if s := worldOf(m).task(tk.ID).Status; s != domain.StatusRunning {
		t.Fatalf("status %s, want RUNNING once the count is readable", s)
	}
}

// Chat commands resolve tasks by id prefix: a store failure there is "try again", not a
// 400 carrying the database's error text.
func TestFindByPrefixReportsAStoreFailure(t *testing.T) {
	m := newTestManager(t)
	tk := createTask(t, m, "x")
	worldOf(m).failNext("tasks.WithIDPrefix", errLocked)
	if _, err := m.FindByPrefix(context.Background(), tk.ID[:8]); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("store failure: %v, want ErrUnavailable", err)
	}
	if _, err := m.FindByPrefix(context.Background(), "ffffffff"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("no match: %v, want ErrNotFound", err)
	}
}

// A task the monitor cannot read is skipped, not reported lost. This was already true
// before ErrUnavailable; the test keeps it true.
func TestPollSkipsATaskItCannotRead(t *testing.T) {
	m := newTestManager(t)
	addHookTask(t, m, "run-1", domain.StatusRunning) // no session record: lost when read
	worldOf(m).failNext("tasks.Get", errLocked)
	m.Poll(context.Background())
	if s := worldOf(m).task("run-1").Status; s != domain.StatusRunning {
		t.Fatalf("status %s after an unreadable poll, want RUNNING", s)
	}
	m.Poll(context.Background())
	if s := worldOf(m).task("run-1").Status; s == domain.StatusRunning {
		t.Fatal("a readable task without a session should be reported lost")
	}
}

// When the change committed but reading the task back fails, the caller still gets the
// task with the change applied, and no error that would invite a retry.
func TestWorktreeChangesSurviveAFailedReRead(t *testing.T) {
	for _, tc := range []struct {
		name string
		run  func(m *Manager, id string) (TaskResult, error)
	}{
		{"archive", func(m *Manager, id string) (TaskResult, error) {
			return m.Archive(context.Background(), id, "tester", ArchiveOptions{})
		}},
		{"remove worktree", func(m *Manager, id string) (TaskResult, error) {
			return m.RemoveWorktree(context.Background(), id, "tester", "")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := ignoredRepo(t, ".env\n")
			m, _, _ := newWorktreeManager(t, repo)
			tk := finishedWorktreeTask(t, m, "reread01-"+tc.name[:3], repo)
			worldOf(m).failAfter("tasks.Get", 1, errLocked) // the read at the start succeeds
			res, err := tc.run(m, tk.ID)
			if err != nil {
				t.Fatal(err)
			}
			if w := worldOf(m); w.fail["tasks.Get"] != nil {
				t.Fatal("the task was never read back: the failure was not exercised")
			}
			if res.ID != tk.ID || res.Status != domain.StatusCompleted || res.WorktreeRemovedAt == nil ||
				res.Worktree == nil || !res.Worktree.Removed {
				t.Fatalf("got %+v / %+v", res.Task, res.Worktree)
			}
			if stored := worldOf(m).task(tk.ID); stored.Archived != res.Archived || stored.WorktreeRemovedAt == nil {
				t.Fatalf("stored %+v, returned %+v", stored, res.Task)
			}
		})
	}
}
