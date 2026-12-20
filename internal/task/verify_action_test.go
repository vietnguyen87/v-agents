package task

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// The task sheet offers a verify run exactly when Verify would start one, and shows a run in
// progress as a disabled button.
func TestVerifyActionFollowsVerifyRules(t *testing.T) {
	ctx := context.Background()
	offer := func(m *Manager) VerifyAction { return m.VerifyAction(ctx, worldOf(m).task("v")) }

	for _, s := range []domain.TaskStatus{domain.StatusCreated, domain.StatusQueued, domain.StatusRunning, domain.StatusWaitingForApproval} {
		m, _, _ := newVerifyManager(t, s)
		if got := offer(m); got != VerifyHidden {
			t.Errorf("%s: %v, want hidden", s, got)
		}
	}
	for _, s := range []domain.TaskStatus{domain.StatusWaitingForInput, domain.StatusCompleted, domain.StatusFailed, domain.StatusCancelled} {
		m, _, _ := newVerifyManager(t, s)
		if got := offer(m); got != VerifyReady {
			t.Errorf("%s: %v, want ready", s, got)
		}
	}

	m, runner, repo := newVerifyManager(t, domain.StatusCompleted)
	hidden := func(name string, edit func(*domain.Task), undo func(*domain.Task)) {
		t.Helper()
		worldOf(m).editTask("v", edit)
		if got := offer(m); got != VerifyHidden {
			t.Errorf("%s: %v, want hidden", name, got)
		}
		worldOf(m).editTask("v", undo)
	}
	repoID := worldOf(m).task("v").RepositoryID
	hidden("no registered repository", func(tk *domain.Task) { tk.RepositoryID = "" }, func(tk *domain.Task) { tk.RepositoryID = repoID })
	removed := time.Now()
	hidden("worktree removed", func(tk *domain.Task) { tk.WorktreePath, tk.WorktreeRemovedAt = repo, &removed },
		func(tk *domain.Task) { tk.WorktreePath, tk.WorktreeRemovedAt = "", nil })
	hidden("work tree gone", func(tk *domain.Task) { tk.WorkingDir = filepath.Join(repo, "gone") }, func(tk *domain.Task) { tk.WorkingDir = repo })
	m.opt.RepoVerify = nil
	if got := offer(m); got != VerifyHidden {
		t.Errorf("no verify command: %v, want hidden", got)
	}
	m.opt.RepoVerify = map[string]VerifySettings{"my-app": {Command: "scripts/gate.sh fast", Timeout: time.Minute}}

	if _, err := m.Verify(ctx, "v", "phone"); err != nil {
		t.Fatal(err)
	}
	if got := offer(m); got != VerifyRunning {
		t.Errorf("during a run: %v, want running", got)
	}
	runner.outcomes <- CheckOutcome{ExitCode: exitCode(0)}
	waitRows(t, m, 1)
	waitIdle(t, m)
	if got := offer(m); got != VerifyReady {
		t.Errorf("after the run: %v, want ready", got)
	}
	m.stopVerifies()
	if got := offer(m); got != VerifyHidden {
		t.Errorf("hostd stopping: %v, want hidden", got)
	}
}

func TestActionsOfferVerify(t *testing.T) {
	waiting := domain.Task{Status: domain.StatusWaitingForInput, SessionID: "s"}
	got := Actions(waiting, true, VerifyReady)
	if len(got) != 4 || got[1] != (domain.Action{ID: "verify", Label: "Run check"}) {
		t.Fatalf("ready: %+v", got)
	}
	got = Actions(waiting, true, VerifyRunning)
	if len(got) != 4 || got[1] != (domain.Action{ID: "verify", Label: "Check running…", Disabled: true}) {
		t.Fatalf("running: %+v", got)
	}
	if got := Actions(waiting, true, VerifyHidden); len(got) != 3 {
		t.Fatalf("hidden: %+v", got)
	}
}
