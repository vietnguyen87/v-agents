package sqlite

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/task"
)

var (
	_ task.Repository   = (*TaskRepo)(nil)
	_ task.SessionStore = (*AgentSessionRepo)(nil)
	_ task.CheckStore   = (*CheckRunRepo)(nil)
)

var taskAt = time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)

// insertTask stores a task with status st, last active at taskAt + offset.
func insertTask(t *testing.T, repo *TaskRepo, id string, st domain.TaskStatus, offset time.Duration, edit ...func(*domain.Task)) domain.Task {
	t.Helper()
	tk := domain.Task{ID: id, Title: "T " + id, RepoPath: "/r", WorkingDir: "/r", Provider: "claude", Category: "coding",
		Mode: "interactive", Isolation: "auto", Status: st, HookTokenHash: "h", CreatedAt: taskAt.Add(offset),
		UpdatedAt: taskAt.Add(offset), LastActivityAt: taskAt.Add(offset)}
	for _, f := range edit {
		f(&tk)
	}
	if err := repo.Insert(context.Background(), tk); err != nil {
		t.Fatal(err)
	}
	return tk
}

func taskIDs(ts []domain.Task) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.ID
	}
	return out
}

func TestTaskRepoRoundTripAndQueries(t *testing.T) {
	db, _ := openTx(t)
	repo, ctx := NewTaskRepo(db), context.Background()
	code := 3
	want := insertTask(t, repo, "a-running", domain.StatusRunning, 3*time.Minute, func(tk *domain.Task) {
		tk.ExitCode, tk.BaseRef, tk.SessionID = &code, "origin/main", "s1"
	})
	insertTask(t, repo, "b-queued-old", domain.StatusQueued, time.Minute)
	insertTask(t, repo, "c-queued-new", domain.StatusQueued, 2*time.Minute)
	insertTask(t, repo, "d-done", domain.StatusCompleted, 4*time.Minute)
	insertTask(t, repo, "e-archived", domain.StatusWaitingForInput, 5*time.Minute, func(tk *domain.Task) { tk.Archived = true })
	insertTask(t, repo, "f-worktree", domain.StatusRunning, 6*time.Minute, func(tk *domain.Task) { tk.WorktreePath = "/wt/f" })

	got, err := repo.Get(ctx, "a-running")
	if err != nil || got.HookTokenHash != "h" || *got.ExitCode != 3 || got.BaseRef != "origin/main" || !got.CreatedAt.Equal(want.CreatedAt) {
		t.Fatalf("round trip: %+v %v", got, err)
	}
	if _, err := repo.Get(ctx, "missing"); !errors.Is(err, task.ErrNotFound) {
		t.Fatalf("missing task: %v", err)
	}
	ls, _ := repo.List(ctx, task.ListFilter{Limit: 10})
	if !slices.Equal(taskIDs(ls), []string{"f-worktree", "d-done", "a-running", "c-queued-new", "b-queued-old"}) {
		t.Fatalf("default list: %v", taskIDs(ls))
	}
	ls, _ = repo.List(ctx, task.ListFilter{ActiveOnly: true, IncludeArchived: true, Limit: 3})
	if !slices.Equal(taskIDs(ls), []string{"f-worktree", "e-archived", "a-running"}) {
		t.Fatalf("active list: %v", taskIDs(ls))
	}
	ls, _ = repo.List(ctx, task.ListFilter{Status: string(domain.StatusQueued), Limit: 10})
	if len(ls) != 2 {
		t.Fatalf("status filter: %v", taskIDs(ls))
	}
	if n, _ := repo.CountActive(ctx); n != 3 {
		t.Fatalf("active count %d, want 3 (archived included)", n)
	}
	if n, _ := repo.CountInMainCheckout(ctx, "/r", "a-running"); n != 1 {
		t.Fatalf("others in the main checkout: %d, want only e-archived", n)
	}
	counts, _ := repo.CountByStatus(ctx)
	if counts[domain.StatusQueued] != 2 || counts[domain.StatusRunning] != 2 || counts[domain.StatusWaitingForInput] != 0 {
		t.Fatalf("counts %v", counts)
	}
	if q, ok, _ := repo.OldestQueued(ctx); !ok || q.ID != "b-queued-old" {
		t.Fatalf("oldest queued %+v %v", q, ok)
	}
	if ts, _ := repo.WithIDPrefix(ctx, "c-q", 2); len(ts) != 1 || ts[0].ID != "c-queued-new" {
		t.Fatalf("prefix %v", taskIDs(ts))
	}
	if ts, _ := repo.ByIDs(ctx, []string{"d-done", "nope"}); len(ts) != 1 {
		t.Fatalf("by ids %v", taskIDs(ts))
	}
}

func TestTaskRepoTransitionFacts(t *testing.T) {
	db, _ := openTx(t)
	repo, ctx := NewTaskRepo(db), context.Background()
	code := 1
	insertTask(t, repo, "t", domain.StatusFailed, 0, func(tk *domain.Task) {
		tk.ExitCode, tk.Archived, tk.ProviderSessionID, tk.BaseCommit = &code, true, "old", "base0"
		fin := taskAt
		tk.FinishedAt = &fin
	})
	at := taskAt.Add(time.Hour)
	tk, _ := repo.Get(ctx, "t")
	tr, _ := tk.TransitionTo(domain.StatusRunning, "agent resumed", at)
	started := at
	got, err := repo.ApplyTransition(ctx, "t", tr, task.TransitionFacts{Launch: &task.LaunchFacts{
		SessionID: "s2", ProviderSessionID: "", HookTokenHash: "h2", StartedAt: &started}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != domain.StatusRunning || got.StatusReason != "agent resumed" || !got.LastActivityAt.Equal(at) ||
		got.SessionID != "s2" || got.ProviderSessionID != "" || got.HookTokenHash != "h2" || got.ExitCode != nil ||
		got.FinishedAt != nil || got.Archived || got.BaseCommit != "base0" || got.StartedAt == nil || !got.StartedAt.Equal(at) {
		t.Fatalf("after launch: %+v", got)
	}

	exit := 0
	tr, _ = got.TransitionTo(domain.StatusCompleted, "agent exited normally", at.Add(time.Minute))
	got, _ = repo.ApplyTransition(ctx, "t", tr, task.TransitionFacts{ExitCode: &exit, ProviderSessionID: "conv-1"})
	if got.Status != domain.StatusCompleted || got.ExitCode == nil || *got.ExitCode != 0 || got.ProviderSessionID != "conv-1" ||
		got.FinishedAt == nil || !got.FinishedAt.Equal(at.Add(time.Minute)) || got.SessionID != "s2" {
		t.Fatalf("after exit: %+v", got)
	}
}

func TestTaskRepoPartialWritesKeepOtherColumns(t *testing.T) {
	db, tx := openTx(t)
	repo, ctx := NewTaskRepo(db), context.Background()
	insertTask(t, repo, "w", domain.StatusCompleted, 0, func(tk *domain.Task) { tk.ProviderSessionID = "conv" })
	removed := taskAt.Add(time.Hour)
	if err := repo.SetWorktree(ctx, "w", "/wt/w", "agent/w", "/wt/w/sub"); err != nil {
		t.Fatal(err)
	}
	repo.Archive(ctx, "w", &removed)
	got, _ := repo.Get(ctx, "w")
	if !got.Archived || got.WorktreeRemovedAt == nil || !got.WorktreeRemovedAt.Equal(removed) || got.WorktreePath != "/wt/w" ||
		got.Branch != "agent/w" || got.WorkingDir != "/wt/w/sub" || got.ProviderSessionID != "conv" {
		t.Fatalf("after archive: %+v", got)
	}
	repo.SetWorktreeRemovedAt(ctx, "w", nil)
	repo.Touch(ctx, "w", removed.Add(time.Minute))
	repo.SetProviderSessionID(ctx, "w", "conv-2")
	got, _ = repo.Get(ctx, "w")
	if got.WorktreeRemovedAt != nil || !got.LastActivityAt.Equal(removed.Add(time.Minute)) || got.ProviderSessionID != "conv-2" || !got.Archived {
		t.Fatalf("after restore: %+v", got)
	}

	// Inside a transaction that rolls back, nothing stays.
	boom := errors.New("boom")
	err := tx.WithinTx(ctx, func(ctx context.Context) error {
		tk, _ := repo.Get(ctx, "w")
		tr, _ := tk.TransitionTo(domain.StatusRunning, "x", taskAt)
		if _, err := repo.ApplyTransition(ctx, "w", tr, task.TransitionFacts{}); err != nil {
			return err
		}
		return boom
	})
	if got, _ := repo.Get(ctx, "w"); !errors.Is(err, boom) || got.Status != domain.StatusCompleted {
		t.Fatalf("rolled back transition left %s (%v)", got.Status, err)
	}
}

func TestAgentSessionRepo(t *testing.T) {
	db, _ := openTx(t)
	repo, ctx := NewAgentSessionRepo(db), context.Background()
	for i, id := range []string{"s1", "s2", "s3"} {
		s := domain.AgentSession{ID: id, TaskID: "t", Provider: "claude", TmuxSession: "pa-" + id, State: domain.SessionActive,
			LogPath: "/l/" + id, CreatedAt: taskAt.Add(time.Duration(i) * time.Minute), UpdatedAt: taskAt}
		if err := repo.Insert(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if _, ok, err := repo.Get(ctx, "nope"); ok || err != nil {
		t.Fatalf("missing session: %v %v", ok, err)
	}
	at := taskAt.Add(time.Hour)
	repo.SetState(ctx, "s1", domain.SessionEnded, at)
	repo.SetState(ctx, "s2", domain.SessionExited, at)
	repo.SetProviderSessionID(ctx, "s2", "conv")
	s1, _, _ := repo.Get(ctx, "s1")
	s2, ok, _ := repo.Get(ctx, "s2")
	if s1.State != domain.SessionEnded || s1.EndedAt == nil || !s1.EndedAt.Equal(at) {
		t.Fatalf("ended: %+v", s1)
	}
	if !ok || s2.State != domain.SessionExited || s2.EndedAt != nil || s2.ProviderSessionID != "conv" || s2.LogPath != "/l/s2" {
		t.Fatalf("exited: %+v", s2)
	}
	all, _ := repo.List(ctx, false, 10)
	active, _ := repo.List(ctx, true, 10)
	if len(all) != 3 || all[0].ID != "s3" || len(active) != 2 || active[0].ID != "s3" || active[1].ID != "s2" {
		t.Fatalf("lists: all %d, active %+v", len(all), active)
	}
}

func TestCheckRunRepo(t *testing.T) {
	db, _ := openTx(t)
	repo, ctx := NewCheckRunRepo(db), context.Background()
	add := func(task, ref string, i int) bool {
		t.Helper()
		code := i
		ok, err := repo.InsertNew(ctx, domain.CheckRun{ID: task + ref, TaskID: task, SessionID: "s", Provider: "claude", Ref: ref,
			Kind: "test", CheckText: "go test ./...", Result: domain.CheckPass, ExitCode: &code, Fingerprint: "fp",
			ObservedAt: taskAt, CreatedAt: taskAt.Add(time.Duration(i) * time.Second)})
		if err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !add("t", "r1", 1) || !add("t", "r2", 2) || !add("t", "r3", 3) || !add("u", "r1", 4) {
		t.Fatal("new runs not stored")
	}
	if add("t", "r1", 5) {
		t.Fatal("the same provider item was stored twice")
	}
	if err := repo.KeepNewest(ctx, "t", 2); err != nil {
		t.Fatal(err)
	}
	rs, _ := repo.Recent(ctx, "t", 10)
	if len(rs) != 2 || rs[0].Ref != "r3" || rs[1].Ref != "r2" || rs[0].Fingerprint != "fp" || *rs[0].ExitCode != 3 {
		t.Fatalf("recent after prune: %+v", rs)
	}
	if other, _ := repo.Recent(ctx, "u", 10); len(other) != 1 {
		t.Fatal("pruning one task touched another")
	}
}

func TestTaskRepoIdleFinished(t *testing.T) {
	db, _ := openTx(t)
	repo, ctx := NewTaskRepo(db), context.Background()
	insertTask(t, repo, "failed-old", domain.StatusFailed, -3*time.Hour)
	insertTask(t, repo, "done-old", domain.StatusCompleted, -2*time.Hour)
	insertTask(t, repo, "cancelled-old", domain.StatusCancelled, -time.Hour)
	insertTask(t, repo, "done-recent", domain.StatusCompleted, time.Hour)
	insertTask(t, repo, "done-archived", domain.StatusCompleted, -4*time.Hour, func(tk *domain.Task) { tk.Archived = true })
	insertTask(t, repo, "waiting-old", domain.StatusWaitingForInput, -4*time.Hour)
	insertTask(t, repo, "queued-old", domain.StatusQueued, -4*time.Hour)

	ts, err := repo.IdleFinished(ctx, taskAt, 10)
	if err != nil || !slices.Equal(taskIDs(ts), []string{"failed-old", "done-old", "cancelled-old"}) {
		t.Fatalf("idle finished: %v %v", taskIDs(ts), err)
	}
	if ts, _ := repo.IdleFinished(ctx, taskAt, 2); !slices.Equal(taskIDs(ts), []string{"failed-old", "done-old"}) {
		t.Fatalf("limit: %v", taskIDs(ts))
	}
	// The cutoff is compared as an instant, whatever its time zone.
	ict := time.FixedZone("ICT", 7*3600)
	if ts, _ := repo.IdleFinished(ctx, taskAt.Add(-90*time.Minute).In(ict), 10); !slices.Equal(taskIDs(ts), []string{"failed-old", "done-old"}) {
		t.Fatalf("cutoff in another zone: %v", taskIDs(ts))
	}
}
