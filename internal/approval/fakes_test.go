package approval

import (
	"bytes"
	"context"
	"log/slog"
	"sort"
	"sync"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

var ctx = context.Background()

// memRepo is an in-memory Repository. SetStatus is conditional under one lock, like the
// table's conditional UPDATE, so races between decisions behave as with SQLite.
type memRepo struct {
	mu    sync.Mutex
	rows  map[string]domain.ApprovalRequest
	order []string // ids in insertion order, to break CreatedAt ties
	// Each *Err field, when set, makes the matching method fail without changing rows.
	setErr, insertErr, getErr, listErr, byIDsErr, pendingErr error
	// beforeSet, when set, runs once before the next SetStatus to the status it names, so
	// a test can put another call exactly between a closer's read and its write.
	beforeSet map[domain.ApprovalStatus]func()
}

func newMemRepo() *memRepo { return &memRepo{rows: map[string]domain.ApprovalRequest{}} }

func (r *memRepo) Insert(_ context.Context, a domain.ApprovalRequest) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.insertErr != nil {
		return r.insertErr
	}
	a.TargetShown, a.InboxFit = "", false // derived, not stored
	r.rows[a.ID] = a
	r.order = append(r.order, a.ID)
	return nil
}

func (r *memRepo) Get(_ context.Context, id string) (domain.ApprovalRequest, bool, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.getErr != nil {
		return domain.ApprovalRequest{}, false, r.getErr
	}
	a, ok := r.rows[id]
	return a, ok, nil
}

// get returns the stored row, for assertions.
func (r *memRepo) get(id string) domain.ApprovalRequest {
	a, _, _ := r.Get(ctx, id)
	return a
}

func (r *memRepo) SetStatus(_ context.Context, id string, from, to domain.ApprovalStatus, note string, at time.Time) (bool, error) {
	r.mu.Lock()
	hook := r.beforeSet[to]
	delete(r.beforeSet, to)
	r.mu.Unlock()
	if hook != nil {
		hook()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.setErr != nil {
		return false, r.setErr
	}
	a, ok := r.rows[id]
	if !ok || a.Status != from {
		return false, nil
	}
	a.Status, a.DecisionNote, a.DecidedAt = to, note, &at
	r.rows[id] = a
	return true, nil
}

func (r *memRepo) ExpireAllPending(_ context.Context, note string, at time.Time) (int64, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.setErr != nil { // a bulk status write fails like SetStatus
		return 0, r.setErr
	}
	var n int64
	for id, a := range r.rows {
		if a.Status == domain.ApprovalPending {
			a.Status, a.DecisionNote, a.DecidedAt = domain.ApprovalExpired, note, &at
			r.rows[id] = a
			n++
		}
	}
	return n, nil
}

// sorted returns the rows matching keep, oldest first (insertion order on equal times).
func (r *memRepo) sorted(keep func(domain.ApprovalRequest) bool) []domain.ApprovalRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []domain.ApprovalRequest
	for _, id := range r.order {
		if a := r.rows[id]; keep(a) {
			out = append(out, a)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out
}

func (r *memRepo) PendingForTask(_ context.Context, taskID string) ([]domain.ApprovalRequest, error) {
	if r.pendingErr != nil {
		return nil, r.pendingErr
	}
	return r.sorted(func(a domain.ApprovalRequest) bool {
		return a.TaskID == taskID && a.Status == domain.ApprovalPending
	}), nil
}

func (r *memRepo) List(_ context.Context, f Filter) ([]domain.ApprovalRequest, error) {
	if r.listErr != nil {
		return nil, r.listErr
	}
	asc := r.sorted(func(a domain.ApprovalRequest) bool {
		return (f.Status == "" || a.Status == f.Status) && (f.TaskID == "" || a.TaskID == f.TaskID)
	})
	var out []domain.ApprovalRequest
	for i := len(asc) - 1; i >= 0 && len(out) < f.Limit; i-- {
		out = append(out, asc[i])
	}
	return out, nil
}

func (r *memRepo) ByIDs(_ context.Context, ids []string) ([]domain.ApprovalRequest, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.byIDsErr != nil {
		return nil, r.byIDsErr
	}
	var out []domain.ApprovalRequest
	for _, id := range ids {
		if a, ok := r.rows[id]; ok {
			out = append(out, a)
		}
	}
	return out, nil
}

// fakeClock is a Clock that moves only when told.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// newManager returns a Manager on an empty in-memory repository and a fake clock. It
// discards logs; newManagerWithLog keeps them.
func newManager(timeout time.Duration) (*Manager, *memRepo, *fakeClock) {
	m, repo, clock, _ := newManagerWithLog(timeout)
	return m, repo, clock
}

// newManagerWithLog is newManager with the log output kept in a buffer.
func newManagerWithLog(timeout time.Duration) (*Manager, *memRepo, *fakeClock, *bytes.Buffer) {
	repo := newMemRepo()
	clock := &fakeClock{t: time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)}
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	return NewManager(repo, clock.now, timeout, log), repo, clock, &logs
}
