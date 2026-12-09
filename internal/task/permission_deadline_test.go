package task

import (
	"context"
	"errors"
	"testing"
	"time"

	"personal-ai-workspace/internal/approval"
	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/storage/sqlite"
)

// hookedRepo is the SQLite approval repository with a hook that runs once before the next
// write to a given status, to put a call exactly between the hook's deadline and its
// expiry write. A hook's error fails that write.
type hookedRepo struct {
	approval.Repository
	on map[domain.ApprovalStatus]func() error
}

func (r *hookedRepo) SetStatus(ctx context.Context, id string, from, to domain.ApprovalStatus, note string, at time.Time) (bool, error) {
	if f, ok := r.on[to]; ok {
		delete(r.on, to)
		if err := f(); err != nil {
			return false, err
		}
	}
	return r.Repository.SetStatus(ctx, id, from, to, note, at)
}

// useHookedApprovals gives m an approval manager on a hooked repository with a short
// timeout. Its clock stays at the start, so a decision is never refused as expired by
// the manager itself; only the hook's wall-clock timer reaches the deadline.
func useHookedApprovals(m *Manager, timeout time.Duration) *hookedRepo {
	repo := &hookedRepo{Repository: sqlite.NewApprovalRepo(m.db), on: map[domain.ApprovalStatus]func() error{}}
	start := time.Now().UTC()
	m.approvals = approval.NewManager(repo, func() time.Time { return start }, timeout, m.log)
	return repo
}

// A phone decision that wins the request just as the hook's timer fires reaches the
// agent: the expiry write loses, and the hook delivers the decision instead of dropping
// it while the phone is told it was approved.
func TestDecisionAtTheDeadlineReachesTheHook(t *testing.T) {
	m, _, _ := newHookManager(t)
	addHookTask(t, m, "d", storage.StatusRunning)
	repo := useHookedApprovals(m, 200*time.Millisecond)
	ids := make(chan string, 1) // hands the approval id to the hook goroutine
	var decideErr error
	repo.on[domain.ApprovalExpired] = func() error {
		_, decideErr = m.approvals.Decide(context.Background(), approval.Response{ID: <-ids, TaskID: "d", Approve: true})
		return nil
	}
	aid, out := permission(t, context.Background(), m, "d", map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "ls"}})
	ids <- aid
	r := result(t, out)
	if decideErr != nil {
		t.Fatalf("decision at the deadline: %v", decideErr)
	}
	if r.err != nil || r.d.Decision != "allow" {
		t.Fatalf("hook returned %+v, %v; want the decision (allow)", r.d, r.err)
	}
	if s := approvalStatus(t, m, aid); s != storage.ApprovalApproved {
		t.Fatalf("status = %s, want approved", s)
	}
}

// When the expiry loses but no signal follows (the row was closed without one), the hook
// gives no answer after a short grace instead of hanging.
func TestDeadlineWithoutSignalGivesNoAnswer(t *testing.T) {
	defer func(g time.Duration) { lateDecisionGrace = g }(lateDecisionGrace)
	lateDecisionGrace = 50 * time.Millisecond
	m, _, _ := newHookManager(t)
	addHookTask(t, m, "n", storage.StatusRunning)
	repo := useHookedApprovals(m, 200*time.Millisecond)
	ids := make(chan string, 1)
	repo.on[domain.ApprovalExpired] = func() error {
		// Close the row behind the manager's back, as ExpireAllPending would.
		_, err := repo.Repository.SetStatus(context.Background(), <-ids, domain.ApprovalPending, domain.ApprovalCancelled, "", time.Now())
		return err
	}
	aid, out := permission(t, context.Background(), m, "n", map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "ls"}})
	ids <- aid
	r := result(t, out)
	if r.err != nil || r.d.Decision != "" || r.d.ApprovalID != aid {
		t.Fatalf("hook returned %+v, %v; want no answer", r.d, r.err)
	}
}

// Once the hook stops listening its waiter is gone even if closing the request failed, so
// a later phone decision is refused instead of reported as delivered to nobody.
func TestHookLeavingReleasesItsWaiterWhenTheWriteFails(t *testing.T) {
	m, _, _ := newHookManager(t)
	addHookTask(t, m, "g", storage.StatusRunning)
	repo := useHookedApprovals(m, time.Minute)
	repo.on[domain.ApprovalAnswered] = func() error { return errors.New("database is locked") }
	ctx, cancel := context.WithCancel(context.Background())
	aid, out := permission(t, ctx, m, "g", map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "ls"}})
	cancel() // the agent killed the hook after an answer in the terminal
	if r := result(t, out); !errors.Is(r.err, context.Canceled) {
		t.Fatalf("hook returned %+v, %v; want cancelled", r.d, r.err)
	}
	if _, err := m.approvals.Decide(context.Background(), approval.Response{ID: aid, TaskID: "g", Approve: true}); !errors.Is(err, approval.ErrNotWaiting) {
		t.Fatalf("decision after the hook left: %v, want ErrNotWaiting", err)
	}
}
