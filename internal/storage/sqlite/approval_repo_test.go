package sqlite

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

var _ approval.Repository = (*ApprovalRepo)(nil)

var approvalAt = time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)

// insertApproval stores a pending request of task created at approvalAt + offset.
func insertApproval(t *testing.T, repo *ApprovalRepo, id, task string, offset time.Duration) domain.ApprovalRequest {
	t.Helper()
	a := domain.ApprovalRequest{ID: id, TaskID: task, SessionID: "s", Provider: "claude", Action: "Bash",
		Target: "ls", Reason: "r", RiskLevel: "medium", ToolInput: `{"command":"ls"}`, InputCut: true,
		Status: domain.ApprovalPending, CreatedAt: approvalAt.Add(offset), ExpiresAt: approvalAt.Add(offset + time.Minute)}
	if err := repo.Insert(context.Background(), a); err != nil {
		t.Fatal(err)
	}
	return a
}

func ids(as []domain.ApprovalRequest) []string {
	out := make([]string, len(as))
	for i, a := range as {
		out[i] = a.ID
	}
	return out
}

func sameIDs(got []domain.ApprovalRequest, want ...string) bool {
	g := ids(got)
	if len(g) != len(want) {
		return false
	}
	for i := range g {
		if g[i] != want[i] {
			return false
		}
	}
	return true
}

// Every stored field comes back; derived fields are not stored.
func TestApprovalRepoRoundTrip(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	repo := NewApprovalRepo(db)
	want := insertApproval(t, repo, "a1", "t1", 0)
	got, ok, err := repo.Get(ctx, "a1")
	if err != nil || !ok {
		t.Fatalf("Get = %v, %v", ok, err)
	}
	if got.ID != want.ID || got.TaskID != want.TaskID || got.SessionID != want.SessionID || got.Provider != want.Provider ||
		got.Action != want.Action || got.Target != want.Target || got.Reason != want.Reason || got.RiskLevel != want.RiskLevel ||
		got.ToolInput != want.ToolInput || got.InputCut != want.InputCut || got.Status != want.Status ||
		got.DecidedAt != nil || !got.CreatedAt.Equal(want.CreatedAt) || !got.ExpiresAt.Equal(want.ExpiresAt) {
		t.Fatalf("round trip:\n got %+v\nwant %+v", got, want)
	}
	if _, ok, err := repo.Get(ctx, "missing"); ok || err != nil {
		t.Fatalf("Get(missing) = %v, %v; want not found, no error", ok, err)
	}
}

// SetStatus changes a request only while it has the expected status.
func TestApprovalRepoSetStatusIsConditional(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	repo := NewApprovalRepo(db)
	insertApproval(t, repo, "a1", "t1", 0)
	decided := approvalAt.Add(time.Second)
	if ok, err := repo.SetStatus(ctx, "a1", domain.ApprovalPending, domain.ApprovalApproved, "fine", decided); !ok || err != nil {
		t.Fatalf("first SetStatus = %v, %v", ok, err)
	}
	if ok, err := repo.SetStatus(ctx, "a1", domain.ApprovalPending, domain.ApprovalRejected, "late", decided); ok || err != nil {
		t.Fatalf("second SetStatus = %v, %v; want unchanged", ok, err)
	}
	if ok, _ := repo.SetStatus(ctx, "missing", domain.ApprovalPending, domain.ApprovalRejected, "", decided); ok {
		t.Fatal("SetStatus changed an unknown request")
	}
	got, _, _ := repo.Get(ctx, "a1")
	if got.Status != domain.ApprovalApproved || got.DecisionNote != "fine" || got.DecidedAt == nil || !got.DecidedAt.Equal(decided) {
		t.Fatalf("stored = %+v", got)
	}
}

// Of many concurrent decisions on one request, the database lets exactly one through.
func TestApprovalRepoConcurrentSetStatusOneWins(t *testing.T) {
	db, _ := openTx(t)
	repo := NewApprovalRepo(db)
	insertApproval(t, repo, "a1", "t1", 0)
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, err := repo.SetStatus(context.Background(), "a1", domain.ApprovalPending, domain.ApprovalApproved, "", approvalAt)
			if err != nil {
				t.Error(err)
			}
			if ok {
				wins.Add(1)
			}
		}()
	}
	wg.Wait()
	if wins.Load() != 1 {
		t.Fatalf("%d calls changed the request, want 1", wins.Load())
	}
}

// SetStatus joins the transaction in ctx: a rollback undoes it.
func TestApprovalRepoJoinsTransaction(t *testing.T) {
	db, tx := openTx(t)
	repo := NewApprovalRepo(db)
	insertApproval(t, repo, "a1", "t1", 0)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	boom := errors.New("boom")
	err := tx.WithinTx(ctx, func(ctx context.Context) error {
		if ok, err := repo.SetStatus(ctx, "a1", domain.ApprovalPending, domain.ApprovalApproved, "", approvalAt); !ok || err != nil {
			t.Fatalf("SetStatus in tx = %v, %v", ok, err)
		}
		if got, _, _ := repo.Get(ctx, "a1"); got.Status != domain.ApprovalApproved {
			t.Fatalf("read in tx sees %s", got.Status)
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("WithinTx = %v", err)
	}
	if got, _, _ := repo.Get(context.Background(), "a1"); got.Status != domain.ApprovalPending {
		t.Fatalf("after rollback status = %s, want pending", got.Status)
	}
}

func TestApprovalRepoExpireAllPending(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	repo := NewApprovalRepo(db)
	insertApproval(t, repo, "a1", "t1", 0)
	insertApproval(t, repo, "a2", "t2", 0)
	insertApproval(t, repo, "a3", "t1", 0)
	repo.SetStatus(ctx, "a3", domain.ApprovalPending, domain.ApprovalRejected, "no", approvalAt)
	n, err := repo.ExpireAllPending(ctx, "restart", approvalAt)
	if err != nil || n != 2 {
		t.Fatalf("ExpireAllPending = %d, %v; want 2", n, err)
	}
	for id, want := range map[string]domain.ApprovalStatus{"a1": domain.ApprovalExpired, "a2": domain.ApprovalExpired, "a3": domain.ApprovalRejected} {
		if got, _, _ := repo.Get(ctx, id); got.Status != want {
			t.Errorf("%s status = %s, want %s", id, got.Status, want)
		}
	}
}

// PendingForTask returns only the task's pending requests, oldest first.
func TestApprovalRepoPendingForTask(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	repo := NewApprovalRepo(db)
	insertApproval(t, repo, "new", "t1", 2*time.Second)
	insertApproval(t, repo, "old", "t1", 0)
	insertApproval(t, repo, "other", "t2", time.Second)
	insertApproval(t, repo, "done", "t1", time.Second)
	repo.SetStatus(ctx, "done", domain.ApprovalPending, domain.ApprovalApproved, "", approvalAt)
	got, err := repo.PendingForTask(ctx, "t1")
	if err != nil || !sameIDs(got, "old", "new") {
		t.Fatalf("PendingForTask = %v, %v; want [old new]", ids(got), err)
	}
}

// List filters by status and task, newest first, at most Limit.
func TestApprovalRepoListAndByIDs(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	repo := NewApprovalRepo(db)
	insertApproval(t, repo, "a1", "t1", 0)
	insertApproval(t, repo, "a2", "t2", time.Second)
	insertApproval(t, repo, "a3", "t1", 2*time.Second)
	repo.SetStatus(ctx, "a3", domain.ApprovalPending, domain.ApprovalRejected, "", approvalAt)
	cases := []struct {
		name string
		f    approval.Filter
		want []string
	}{
		{"all", approval.Filter{Limit: 10}, []string{"a3", "a2", "a1"}},
		{"limit", approval.Filter{Limit: 2}, []string{"a3", "a2"}},
		{"task", approval.Filter{TaskID: "t1", Limit: 10}, []string{"a3", "a1"}},
		{"status", approval.Filter{Status: domain.ApprovalPending, Limit: 10}, []string{"a2", "a1"}},
		{"both", approval.Filter{Status: domain.ApprovalPending, TaskID: "t1", Limit: 10}, []string{"a1"}},
	}
	for _, c := range cases {
		got, err := repo.List(ctx, c.f)
		if err != nil || !sameIDs(got, c.want...) {
			t.Errorf("%s: List = %v, %v; want %v", c.name, ids(got), err, c.want)
		}
	}
	got, err := repo.ByIDs(ctx, []string{"a3", "a1", "missing"})
	if err != nil || len(got) != 2 {
		t.Fatalf("ByIDs = %v, %v; want a1 and a3", ids(got), err)
	}
}

// Once the database is unusable, every repository call returns the error instead of an empty
// result that could be read as "no such request" or "nothing pending".
func TestApprovalRepoReportsDatabaseErrors(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	repo := NewApprovalRepo(db)
	insertApproval(t, repo, "a1", "t1", 0)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := repo.Get(ctx, "a1"); err == nil {
		t.Error("Get: no error on a closed database")
	}
	if err := repo.Insert(ctx, domain.ApprovalRequest{ID: "a2", TaskID: "t1", Status: domain.ApprovalPending}); err == nil {
		t.Error("Insert: no error on a closed database")
	}
	if _, err := repo.SetStatus(ctx, "a1", domain.ApprovalPending, domain.ApprovalApproved, "", approvalAt); err == nil {
		t.Error("SetStatus: no error on a closed database")
	}
	if _, err := repo.ExpireAllPending(ctx, "x", approvalAt); err == nil {
		t.Error("ExpireAllPending: no error on a closed database")
	}
	if _, err := repo.PendingForTask(ctx, "t1"); err == nil {
		t.Error("PendingForTask: no error on a closed database")
	}
	if _, err := repo.List(ctx, approval.Filter{Limit: 10}); err == nil {
		t.Error("List: no error on a closed database")
	}
	if _, err := repo.ByIDs(ctx, []string{"a1"}); err == nil {
		t.Error("ByIDs: no error on a closed database")
	}
}

// Concurrent decisions through the Manager on the real database: one is stored and delivered,
// the others are refused, and the hook hears one answer that matches the stored status.
func TestApprovalManagerConcurrentDecideOverSQLite(t *testing.T) {
	db, _ := openTx(t)
	repo := NewApprovalRepo(db)
	m := approval.NewManager(repo, func() time.Time { return approvalAt }, time.Minute, slog.New(slog.NewTextHandler(io.Discard, nil)))
	rec, wait, err := m.Create(context.Background(), approval.Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "ls"}})
	if err != nil {
		t.Fatal(err)
	}
	const n = 12
	results := make(chan error, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(approve bool) {
			defer wg.Done()
			_, err := m.Decide(context.Background(), approval.Response{ID: rec.ID, TaskID: "t1", Approve: approve})
			results <- err
		}(i%2 == 0)
	}
	wg.Wait()
	close(results)
	wins := 0
	for err := range results {
		switch {
		case err == nil:
			wins++
		case errors.Is(err, approval.ErrDuplicate), errors.Is(err, approval.ErrNotWaiting):
		default:
			t.Errorf("unexpected error: %v", err)
		}
	}
	if wins != 1 {
		t.Fatalf("%d decisions succeeded, want 1", wins)
	}
	d := <-wait
	select {
	case extra := <-wait:
		t.Fatalf("hook heard a second answer: %+v", extra)
	default:
	}
	got, _, _ := repo.Get(context.Background(), rec.ID)
	want := map[bool]domain.ApprovalStatus{true: domain.ApprovalApproved, false: domain.ApprovalRejected}[d.Allow]
	if got.Status != want {
		t.Fatalf("stored %s but the hook heard allow=%v", got.Status, d.Allow)
	}
}
