package task

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/gitexec"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/terminal"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

// world is an in-memory database behind the task ports, the event store and the approval
// repository. Like the SQLite pool it has a single connection: a transaction holds it
// until it ends, and a store call outside a transaction waits for it, so code that skips
// the transaction's ctx blocks here as it would in production.
type world struct {
	conn sync.Mutex // the one connection
	mu   sync.Mutex // guards the fields below

	tasks     map[string]domain.Task
	sessions  map[string]domain.AgentSession
	checks    []domain.CheckRun
	events    []domain.Event
	approvals map[string]domain.ApprovalRequest
	audits    []auditEntry
	fail      map[string]error // store call -> error it returns once
	skip      map[string]int   // store call -> successful calls left before fail applies
}

type auditEntry struct{ Actor, Action, Target, Detail string }

func newWorld() *world {
	return &world{tasks: map[string]domain.Task{}, sessions: map[string]domain.AgentSession{},
		approvals: map[string]domain.ApprovalRequest{}, fail: map[string]error{}, skip: map[string]int{}}
}

type txKey struct{}

type txState struct{ after []func() }

// call runs fn as one store call named op. Like a database driver it refuses a cancelled
// ctx, so a write that must outlive a request is caught using the request's ctx.
func (w *world) call(ctx context.Context, op string, fn func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, ok := ctx.Value(txKey{}).(*txState); !ok {
		w.conn.Lock()
		defer w.conn.Unlock()
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := w.fail[op]; err != nil {
		if w.skip[op] > 0 {
			w.skip[op]--
			return fn()
		}
		delete(w.fail, op)
		return err
	}
	return fn()
}

// failNext makes the next store call named op return err.
func (w *world) failNext(op string, err error) { w.failAfter(op, 0, err) }

// failAfter lets n store calls named op succeed, then makes the next one return err.
func (w *world) failAfter(op string, n int, err error) {
	w.mu.Lock()
	w.fail[op], w.skip[op] = err, n
	w.mu.Unlock()
}

type snapshot struct {
	tasks     map[string]domain.Task
	sessions  map[string]domain.AgentSession
	checks    []domain.CheckRun
	events    []domain.Event
	approvals map[string]domain.ApprovalRequest
	audits    []auditEntry
}

func (w *world) snapshot() snapshot {
	w.mu.Lock()
	defer w.mu.Unlock()
	return snapshot{maps.Clone(w.tasks), maps.Clone(w.sessions), slices.Clone(w.checks), slices.Clone(w.events),
		maps.Clone(w.approvals), slices.Clone(w.audits)}
}

func (w *world) restore(s snapshot) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.tasks, w.sessions, w.checks, w.events, w.approvals, w.audits = s.tasks, s.sessions, s.checks, s.events, s.approvals, s.audits
}

// memTx implements domain.TxRunner on the world: a failed or panicking transaction
// restores everything stored before it.
type memTx struct{ w *world }

func (x memTx) WithinTx(ctx context.Context, fn func(context.Context) error) (err error) {
	if _, ok := ctx.Value(txKey{}).(*txState); ok {
		return fn(ctx)
	}
	x.w.conn.Lock()
	snap, st := x.w.snapshot(), &txState{}
	defer func() {
		if p := recover(); p != nil {
			x.w.restore(snap)
			x.w.conn.Unlock()
			panic(p)
		}
	}()
	if err := fn(context.WithValue(ctx, txKey{}, st)); err != nil {
		x.w.restore(snap)
		x.w.conn.Unlock()
		return err
	}
	x.w.conn.Unlock()
	for _, f := range st.after {
		f()
	}
	return nil
}

func (x memTx) AfterCommit(ctx context.Context, fn func()) {
	if st, ok := ctx.Value(txKey{}).(*txState); ok {
		st.after = append(st.after, fn)
		return
	}
	fn()
}

// memTasks implements Repository.
type memTasks struct{ w *world }

func (r memTasks) Insert(ctx context.Context, t domain.Task) error {
	return r.w.call(ctx, "tasks.Insert", func() error {
		if _, ok := r.w.tasks[t.ID]; ok {
			return errors.New("duplicate task id")
		}
		r.w.tasks[t.ID] = t
		return nil
	})
}

func (r memTasks) Get(ctx context.Context, id string) (t domain.Task, err error) {
	err = r.w.call(ctx, "tasks.Get", func() error {
		var ok bool
		if t, ok = r.w.tasks[id]; !ok {
			return ErrNotFound
		}
		return nil
	})
	return t, err
}

func (r memTasks) where(ctx context.Context, op string, keep func(domain.Task) bool) (out []domain.Task, err error) {
	err = r.w.call(ctx, op, func() error {
		for _, t := range r.w.tasks {
			if keep(t) {
				out = append(out, t)
			}
		}
		return nil
	})
	return out, err
}

func (r memTasks) ByIDs(ctx context.Context, ids []string) ([]domain.Task, error) {
	return r.where(ctx, "tasks.ByIDs", func(t domain.Task) bool { return slices.Contains(ids, t.ID) })
}

func (r memTasks) List(ctx context.Context, f ListFilter) ([]domain.Task, error) {
	out, err := r.where(ctx, "tasks.List", func(t domain.Task) bool {
		return (f.IncludeArchived || !t.Archived) && (f.Status == "" || string(t.Status) == f.Status) &&
			(!f.ActiveOnly || t.Status == domain.StatusQueued || t.Status.Active())
	})
	sort.Slice(out, func(i, j int) bool { return out[i].LastActivityAt.After(out[j].LastActivityAt) })
	return out[:min(len(out), f.Limit)], err
}

func (r memTasks) WithIDPrefix(ctx context.Context, prefix string, limit int) ([]domain.Task, error) {
	out, err := r.where(ctx, "tasks.WithIDPrefix", func(t domain.Task) bool { return strings.HasPrefix(t.ID, prefix) })
	return out[:min(len(out), limit)], err
}

func (r memTasks) CountByStatus(ctx context.Context) (map[domain.TaskStatus]int64, error) {
	ts, err := r.where(ctx, "tasks.CountByStatus", func(t domain.Task) bool { return !t.Archived })
	out := map[domain.TaskStatus]int64{}
	for _, t := range ts {
		out[t.Status]++
	}
	return out, err
}

func (r memTasks) CountActive(ctx context.Context) (int64, error) {
	ts, err := r.where(ctx, "tasks.CountActive", func(t domain.Task) bool { return t.Status.Active() })
	return int64(len(ts)), err
}

func (r memTasks) CountInMainCheckout(ctx context.Context, repoPath, excludeID string) (int64, error) {
	ts, err := r.where(ctx, "tasks.CountInMainCheckout", func(t domain.Task) bool {
		return t.ID != excludeID && t.RepoPath == repoPath && t.WorktreePath == "" && t.Status.Active()
	})
	return int64(len(ts)), err
}

func (r memTasks) OldestQueued(ctx context.Context) (domain.Task, bool, error) {
	ts, err := r.where(ctx, "tasks.OldestQueued", func(t domain.Task) bool { return t.Status == domain.StatusQueued })
	if err != nil || len(ts) == 0 {
		return domain.Task{}, false, err
	}
	sort.Slice(ts, func(i, j int) bool { return ts[i].CreatedAt.Before(ts[j].CreatedAt) })
	return ts[0], true, nil
}

func (r memTasks) IdleFinished(ctx context.Context, before time.Time, limit int) ([]domain.Task, error) {
	ts, err := r.where(ctx, "tasks.IdleFinished", func(t domain.Task) bool {
		return t.Status.Terminal() && !t.Archived && t.LastActivityAt.Before(before)
	})
	sort.Slice(ts, func(i, j int) bool { return ts[i].LastActivityAt.Before(ts[j].LastActivityAt) })
	return ts[:min(len(ts), limit)], err
}

// edit changes a stored task in one store call named op.
func (r memTasks) edit(ctx context.Context, op, id string, f func(*domain.Task)) error {
	return r.w.call(ctx, op, func() error {
		t, ok := r.w.tasks[id]
		if !ok {
			return nil // like an UPDATE that matches no row
		}
		f(&t)
		r.w.tasks[id] = t
		return nil
	})
}

func (r memTasks) ApplyTransition(ctx context.Context, id string, tr domain.Transition, f TransitionFacts) (domain.Task, error) {
	err := r.edit(ctx, "tasks.ApplyTransition", id, func(t *domain.Task) {
		t.Status, t.StatusReason, t.UpdatedAt, t.LastActivityAt = tr.To, tr.Reason, tr.At, tr.At
		if tr.Finished != nil {
			t.FinishedAt = tr.Finished
		}
		if l := f.Launch; l != nil {
			t.SessionID, t.ProviderSessionID, t.HookTokenHash = l.SessionID, l.ProviderSessionID, l.HookTokenHash
			t.ExitCode, t.FinishedAt, t.Archived = nil, nil, false
			if l.BaseCommit != "" {
				t.BaseCommit = l.BaseCommit
			}
			if l.StartedAt != nil {
				t.StartedAt = l.StartedAt
			}
		}
		if f.ExitCode != nil {
			t.ExitCode = f.ExitCode
		}
		if f.ProviderSessionID != "" {
			t.ProviderSessionID = f.ProviderSessionID
		}
	})
	if err != nil {
		return domain.Task{}, err
	}
	return r.Get(ctx, id)
}

func (r memTasks) SetWorktree(ctx context.Context, id, path, branch, workingDir string) error {
	return r.edit(ctx, "tasks.SetWorktree", id, func(t *domain.Task) { t.WorktreePath, t.Branch, t.WorkingDir = path, branch, workingDir })
}

func (r memTasks) SetWorktreeRemovedAt(ctx context.Context, id string, at *time.Time) error {
	return r.edit(ctx, "tasks.SetWorktreeRemovedAt", id, func(t *domain.Task) { t.WorktreeRemovedAt = at })
}

func (r memTasks) Archive(ctx context.Context, id string, worktreeRemovedAt *time.Time) error {
	return r.edit(ctx, "tasks.Archive", id, func(t *domain.Task) {
		t.Archived = true
		if worktreeRemovedAt != nil {
			t.WorktreeRemovedAt = worktreeRemovedAt
		}
	})
}

func (r memTasks) Touch(ctx context.Context, id string, at time.Time) error {
	return r.edit(ctx, "tasks.Touch", id, func(t *domain.Task) { t.LastActivityAt = at })
}

func (r memTasks) SetProviderSessionID(ctx context.Context, id, sid string) error {
	return r.edit(ctx, "tasks.SetProviderSessionID", id, func(t *domain.Task) { t.ProviderSessionID = sid })
}

// memSessions implements SessionStore.
type memSessions struct{ w *world }

func (r memSessions) Insert(ctx context.Context, s domain.AgentSession) error {
	return r.w.call(ctx, "sessions.Insert", func() error { r.w.sessions[s.ID] = s; return nil })
}

func (r memSessions) Get(ctx context.Context, id string) (s domain.AgentSession, ok bool, err error) {
	err = r.w.call(ctx, "sessions.Get", func() error { s, ok = r.w.sessions[id]; return nil })
	return s, ok, err
}

func (r memSessions) List(ctx context.Context, activeOnly bool, limit int) (out []domain.AgentSession, err error) {
	err = r.w.call(ctx, "sessions.List", func() error {
		for _, s := range r.w.sessions {
			if !activeOnly || s.State == domain.SessionActive || s.State == domain.SessionExited {
				out = append(out, s)
			}
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.After(out[j].CreatedAt) })
	return out[:min(len(out), limit)], err
}

func (r memSessions) SetState(ctx context.Context, id string, state domain.SessionState, at time.Time) error {
	return r.w.call(ctx, "sessions.SetState", func() error {
		if s, ok := r.w.sessions[id]; ok {
			s.State, s.UpdatedAt = state, at
			if state == domain.SessionEnded || state == domain.SessionLost {
				s.EndedAt = &at
			}
			r.w.sessions[id] = s
		}
		return nil
	})
}

func (r memSessions) SetProviderSessionID(ctx context.Context, id, sid string) error {
	return r.w.call(ctx, "sessions.SetProviderSessionID", func() error {
		if s, ok := r.w.sessions[id]; ok {
			s.ProviderSessionID = sid
			r.w.sessions[id] = s
		}
		return nil
	})
}

// memChecks implements CheckStore with the (task_id, ref) unique index.
type memChecks struct{ w *world }

func (r memChecks) InsertNew(ctx context.Context, c domain.CheckRun) (stored bool, err error) {
	err = r.w.call(ctx, "checks.InsertNew", func() error {
		for _, x := range r.w.checks {
			if x.TaskID == c.TaskID && x.Ref == c.Ref {
				return nil
			}
		}
		r.w.checks = append(r.w.checks, c)
		stored = true
		return nil
	})
	return stored, err
}

func (r memChecks) KeepNewest(ctx context.Context, taskID string, n int) error {
	return r.w.call(ctx, "checks.KeepNewest", func() error {
		var mine int
		for i := len(r.w.checks) - 1; i >= 0; i-- { // newest last
			if r.w.checks[i].TaskID != taskID {
				continue
			}
			if mine++; mine > n {
				r.w.checks = slices.Delete(r.w.checks, i, i+1)
			}
		}
		return nil
	})
}

func (r memChecks) Recent(ctx context.Context, taskID string, limit int) (out []domain.CheckRun, err error) {
	err = r.w.call(ctx, "checks.Recent", func() error {
		for i := len(r.w.checks) - 1; i >= 0 && len(out) < limit; i-- {
			if r.w.checks[i].TaskID == taskID {
				out = append(out, r.w.checks[i])
			}
		}
		return nil
	})
	return out, err
}

// memEvents implements event.Store.
type memEvents struct{ w *world }

func (s memEvents) NextSessionSeq(ctx context.Context, sessionID string) (n int64, err error) {
	err = s.w.call(ctx, "events.NextSessionSeq", func() error {
		for _, e := range s.w.events {
			if e.SessionID == sessionID {
				n = max(n, e.SessionSeq)
			}
		}
		n++
		return nil
	})
	return n, err
}

func (s memEvents) Append(ctx context.Context, e *domain.Event) error {
	return s.w.call(ctx, "events.Append", func() error {
		e.Seq = int64(len(s.w.events)) + 1
		s.w.events = append(s.w.events, *e)
		return nil
	})
}

func (s memEvents) Query(ctx context.Context, q event.Query) (out []domain.Event, err error) {
	err = s.w.call(ctx, "events.Query", func() error {
		for _, e := range s.w.events {
			if e.Seq > q.SinceSeq && (q.TaskID == "" || e.TaskID == q.TaskID) && (q.SessionID == "" || e.SessionID == q.SessionID) &&
				(len(q.Types) == 0 || slices.Contains(q.Types, e.Type)) {
				out = append(out, e)
			}
		}
		return nil
	})
	if q.Latest {
		return out[max(0, len(out)-q.Limit):], err
	}
	return out[:min(len(out), q.Limit)], err
}

func (s memEvents) LatestSeq(ctx context.Context) (n int64, err error) {
	err = s.w.call(ctx, "events.LatestSeq", func() error { n = int64(len(s.w.events)); return nil })
	return n, err
}

func (s memEvents) DeleteBefore(context.Context, time.Time) error { return nil }

// memApprovals implements approval.Repository.
type memApprovals struct{ w *world }

func (r memApprovals) Insert(ctx context.Context, a domain.ApprovalRequest) error {
	return r.w.call(ctx, "approvals.Insert", func() error { r.w.approvals[a.ID] = a; return nil })
}

func (r memApprovals) Get(ctx context.Context, id string) (a domain.ApprovalRequest, ok bool, err error) {
	err = r.w.call(ctx, "approvals.Get", func() error { a, ok = r.w.approvals[id]; return nil })
	return a, ok, err
}

func (r memApprovals) SetStatus(ctx context.Context, id string, from, to domain.ApprovalStatus, note string, at time.Time) (changed bool, err error) {
	err = r.w.call(ctx, "approvals.SetStatus", func() error {
		a, ok := r.w.approvals[id]
		if !ok || a.Status != from {
			return nil
		}
		a.Status, a.DecisionNote, a.DecidedAt = to, note, &at
		r.w.approvals[id] = a
		changed = true
		return nil
	})
	return changed, err
}

func (r memApprovals) ExpireAllPending(ctx context.Context, note string, at time.Time) (n int64, err error) {
	err = r.w.call(ctx, "approvals.ExpireAllPending", func() error {
		for id, a := range r.w.approvals {
			if a.Status == domain.ApprovalPending {
				a.Status, a.DecisionNote, a.DecidedAt = domain.ApprovalExpired, note, &at
				r.w.approvals[id] = a
				n++
			}
		}
		return nil
	})
	return n, err
}

func (r memApprovals) find(ctx context.Context, op string, keep func(domain.ApprovalRequest) bool) (out []domain.ApprovalRequest, err error) {
	err = r.w.call(ctx, op, func() error {
		for _, a := range r.w.approvals {
			if keep(a) {
				out = append(out, a)
			}
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].CreatedAt.Before(out[j].CreatedAt) })
	return out, err
}

func (r memApprovals) PendingForTask(ctx context.Context, taskID string) ([]domain.ApprovalRequest, error) {
	return r.find(ctx, "approvals.PendingForTask", func(a domain.ApprovalRequest) bool {
		return a.TaskID == taskID && a.Status == domain.ApprovalPending
	})
}

func (r memApprovals) List(ctx context.Context, f approval.Filter) ([]domain.ApprovalRequest, error) {
	out, err := r.find(ctx, "approvals.List", func(a domain.ApprovalRequest) bool {
		return (f.Status == "" || a.Status == f.Status) && (f.TaskID == "" || a.TaskID == f.TaskID)
	})
	slices.Reverse(out)
	return out[:min(len(out), f.Limit)], err
}

func (r memApprovals) ByIDs(ctx context.Context, ids []string) ([]domain.ApprovalRequest, error) {
	return r.find(ctx, "approvals.ByIDs", func(a domain.ApprovalRequest) bool { return slices.Contains(ids, a.ID) })
}

// memAudit implements Auditor; like security.Auditor it only logs a failed write.
type memAudit struct{ w *world }

func (a memAudit) Record(ctx context.Context, actor, action, target, detail string) {
	_ = a.w.call(ctx, "audit.Record", func() error {
		a.w.audits = append(a.w.audits, auditEntry{actor, action, target, detail})
		return nil
	})
}

// recUsage implements UsageRecorder.
type recUsage struct {
	mu     sync.Mutex
	runs   []string // "task session in/out"
	limits map[string][]agent.Limit
}

func (u *recUsage) RecordLimits(_ context.Context, provider string, l []agent.Limit) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(l) == 0 {
		return nil
	}
	if u.limits == nil {
		u.limits = map[string][]agent.Limit{}
	}
	u.limits[provider] = l
	return nil
}

func (u *recUsage) Record(_ context.Context, taskID, _, sessionID string, x *agent.Usage) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.runs = append(u.runs, fmt.Sprintf("%s %s %d/%d", taskID, sessionID, x.InputTokens, x.OutputTokens))
	return nil
}

// recInbox implements Inbox.
type recInbox struct {
	mu     sync.Mutex
	marked []string
}

func (i *recInbox) MarkWaitingInputRead(_ context.Context, taskID string) error {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.marked = append(i.marked, taskID)
	return nil
}

// fakePane is one session of fakeRunner.
type fakePane struct {
	dir    string
	argv   []string
	dead   bool
	exit   int
	screen string
	input  []string // "text:…" and "key:…" in the order received
}

// fakeRunner implements SessionRunner in memory.
type fakeRunner struct {
	mu       sync.Mutex
	panes    map[string]*fakePane
	killed   []string
	startErr error
	// sendGate, when set, holds every SendText until it is closed (a slow terminal).
	sendGate chan struct{}
}

func newFakeRunner() *fakeRunner { return &fakeRunner{panes: map[string]*fakePane{}} }

func (r *fakeRunner) Start(name, dir string, argv []string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.startErr != nil {
		return r.startErr
	}
	r.panes[name] = &fakePane{dir: dir, argv: argv}
	return nil
}

func (r *fakeRunner) PipeTo(string, string) error { return nil }

func (r *fakeRunner) State(name string) (terminal.PaneState, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.panes[name]
	if !ok {
		return terminal.PaneState{}, nil
	}
	return terminal.PaneState{Exists: true, Dead: p.dead, ExitStatus: p.exit}, nil
}

func (r *fakeRunner) Capture(name string, _ int, _ bool) (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.panes[name]
	if !ok {
		return "", terminal.ErrNoSession
	}
	return p.screen, nil
}

func (r *fakeRunner) SendText(name, text string) error {
	if r.sendGate != nil {
		<-r.sendGate
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.panes[name]; ok && text != "" {
		p.input = append(p.input, "text:"+text)
	}
	return nil
}

func (r *fakeRunner) SendKeys(name string, keys ...string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, k := range keys {
		if !terminal.ValidKey(k) {
			return fmt.Errorf("key %q is not allowed", k)
		}
		if p, ok := r.panes[name]; ok {
			p.input = append(p.input, "key:"+k)
		}
	}
	return nil
}

func (r *fakeRunner) Resize(string, int, int) error { return nil }

func (r *fakeRunner) Kill(name string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.panes, name)
	r.killed = append(r.killed, name)
	return nil
}

func (r *fakeRunner) List(prefix string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for name := range r.panes {
		if strings.HasPrefix(name, prefix) {
			out = append(out, name)
		}
	}
	return out, nil
}

func (r *fakeRunner) AttachCommand(name string) string { return "tmux attach -t " + name }

// pane returns a copy of the named session's state; ok is false when it does not exist.
func (r *fakeRunner) pane(name string) (fakePane, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p, ok := r.panes[name]
	if !ok {
		return fakePane{}, false
	}
	return *p, true
}

// exit marks the named session's agent as exited with code.
func (r *fakeRunner) exit(name string, code int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.panes[name]; ok {
		p.dead, p.exit = true, code
	}
}

// setScreen sets what the named session shows.
func (r *fakeRunner) setScreen(name, screen string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.panes[name]; ok {
		p.screen = screen
	}
}

// vanish removes a session as if tmux lost it.
func (r *fakeRunner) vanish(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.panes, name)
}

// fakeProvider is an agent.Provider that launches nothing real.
type fakeProvider struct {
	id        string
	resume    bool
	launchErr error
	usage     *agent.Usage
	launches  []agent.LaunchRequest
	model     bool     // takes a model
	efforts   []string // effort values it takes
}

func (p *fakeProvider) ID() string { return p.id }

func (p *fakeProvider) Capabilities() agent.Capabilities {
	return agent.Capabilities{Provider: p.id, DisplayName: "Fake " + p.id, Resume: p.resume,
		Modes: []string{agent.ModeInteractive, agent.ModeHeadless}, Model: p.model, Efforts: p.efforts}
}

func (p *fakeProvider) Detect() (bool, string) { return true, "test" }

func (p *fakeProvider) Launch(req agent.LaunchRequest) (agent.Launch, error) {
	p.launches = append(p.launches, req)
	if p.launchErr != nil {
		return agent.Launch{}, p.launchErr
	}
	return agent.Launch{Argv: []string{p.id, "--task", req.TaskID}}, nil
}

func (p *fakeProvider) Usage(agent.UsageSource) (*agent.Usage, error) { return p.usage, nil }

// promptProvider is a fakeProvider whose startup screen asks to trust the folder.
type promptProvider struct{ fakeProvider }

func (p *promptProvider) DetectPrompt(screen string) (agent.TerminalPrompt, bool) {
	if strings.Contains(screen, "Trust this folder?") {
		return agent.TerminalPrompt{Kind: "folder_trust", Label: "Folder trust question"}, true
	}
	return agent.TerminalPrompt{}, false
}

// fakeProviders implements Providers.
type fakeProviders struct {
	byID        map[string]agent.Provider
	unavailable map[string]string // id -> why Detect fails
}

func newFakeProviders(ps ...agent.Provider) *fakeProviders {
	f := &fakeProviders{byID: map[string]agent.Provider{}, unavailable: map[string]string{}}
	for _, p := range ps {
		f.byID[p.ID()] = p
	}
	return f
}

func (f *fakeProviders) Get(id string) (agent.Provider, error) {
	if p, ok := f.byID[id]; ok {
		return p, nil
	}
	return nil, fmt.Errorf("unknown provider %q", id)
}

func (f *fakeProviders) Detect(p agent.Provider) (bool, string) {
	if why, ok := f.unavailable[p.ID()]; ok {
		return false, why
	}
	return true, "test"
}

// fakeWorkspace implements Workspace for tasks outside git: every folder is allowed and
// none is a repository. Worktree calls are recorded and succeed.
type fakeWorkspace struct {
	mu       sync.Mutex
	created  []string // task ids
	restored []string // worktree paths
}

func (f *fakeWorkspace) FindRepository(_ context.Context, idOrName string) (domain.Repository, error) {
	return domain.Repository{}, fmt.Errorf("repository %q not found", idOrName)
}

func (f *fakeWorkspace) CheckPath(p string) (string, error) { return filepath.Abs(p) }
func (f *fakeWorkspace) IsGitRepo(string) bool              { return false }
func (f *fakeWorkspace) Toplevel(string) (string, error) {
	return "", errors.New("not a git repository")
}
func (f *fakeWorkspace) CurrentBranch(string) string       { return "" }
func (f *fakeWorkspace) HeadCommit(string) (string, error) { return "", errors.New("no commit") }
func (f *fakeWorkspace) EmptyTree(string) string           { return "" }
func (f *fakeWorkspace) RefUpdated(string, string) string  { return "" }
func (f *fakeWorkspace) FetchRef(string, string, string) error {
	return nil
}

func (f *fakeWorkspace) StartRef(_, ref string) (string, string, string, error) {
	return ref, "", "", nil
}
func (f *fakeWorkspace) ResolveStart(_, ref string) (string, error) { return ref, nil }

func (f *fakeWorkspace) CreateWorktree(repoPath, taskID, _ string) (string, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = append(f.created, taskID)
	return filepath.Join(repoPath+"-worktrees", taskID), "agent/" + taskID[:min(8, len(taskID))], nil
}

func (f *fakeWorkspace) RestoreWorktree(_, wtPath, _, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.restored = append(f.restored, wtPath)
	return nil
}

func (f *fakeWorkspace) ObjectExists(string, string) bool { return false }
func (f *fakeWorkspace) BranchStart(string, string) (string, error) {
	return "", errors.New("not a git repository")
}
func (f *fakeWorkspace) Changes(string, string) ([]workspace.FileChange, bool, error) {
	return nil, false, errors.New("not a git repository")
}
func (f *fakeWorkspace) FindChange(string, string, string) (workspace.FileChange, error) {
	return workspace.FileChange{}, errors.New("not a git repository")
}
func (f *fakeWorkspace) FilePatch(string, string, workspace.FileChange) (string, bool, bool, error) {
	return "", false, false, errors.New("not a git repository")
}
func (f *fakeWorkspace) HeadOrEmptyTree(string) string { return "" }
func (f *fakeWorkspace) Fingerprint(context.Context, string, string) (string, error) {
	return "", errors.New("not a git repository")
}

// realGit is a workspace.Manager on the real git adapter, for tests that run git; it
// allows every folder under the system temp dir.
func realGit() *workspace.Manager {
	return workspace.NewManager(&memRepoStore{}, security.NewPathGuard([]string{os.TempDir()}), gitexec.New(), "")
}

func (f *fakeWorkspace) CopyIncluded(string, string) (workspace.IncludeResult, error) {
	return workspace.IncludeResult{}, nil
}

func (f *fakeWorkspace) PreviewRemoval(string, string, string, string) (workspace.Preview, error) {
	return workspace.Preview{}, nil
}

func (f *fakeWorkspace) RemoveWorktree(string, string, string, string, string) (workspace.RemoveResult, workspace.Preview, error) {
	return workspace.RemoveResult{}, workspace.Preview{}, nil
}

// memRepoStore implements workspace.RepositoryStore for a real workspace.Manager.
type memRepoStore struct {
	mu    sync.Mutex
	repos []domain.Repository
}

func (s *memRepoStore) Insert(_ context.Context, r domain.Repository) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, x := range s.repos {
		if x.Name == r.Name || x.Path == r.Path {
			return workspace.ErrRepositoryExists
		}
	}
	s.repos = append(s.repos, r)
	return nil
}

func (s *memRepoStore) List(context.Context) ([]domain.Repository, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.repos), nil
}

func (s *memRepoStore) Find(_ context.Context, idOrName string) (domain.Repository, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.repos {
		if r.ID == idOrName || r.Name == idOrName {
			return r, true, nil
		}
	}
	return domain.Repository{}, false, nil
}

// testClock is a settable domain.Clock.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// newTestManager builds a manager on fakes only: no SQLite, tmux or git. The real event
// bus and approval manager run on the in-memory world. edit adjusts the deps and options.
func newTestManager(t *testing.T, edit ...func(*Deps, *Options)) *Manager {
	t.Helper()
	w := newWorld()
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	tx := memTx{w}
	d := Deps{
		Tasks: memTasks{w}, Sessions: memSessions{w}, Checks: memChecks{w}, Tx: tx, Now: domain.SystemClock,
		Runner: newFakeRunner(), Workspace: &fakeWorkspace{},
		Providers: newFakeProviders(&fakeProvider{id: "claude", resume: true}, &fakeProvider{id: "codex", resume: true}),
		Approvals: approval.NewManager(memApprovals{w}, domain.SystemClock, time.Minute, log),
		Events:    event.NewBus(memEvents{w}, tx, domain.SystemClock, log),
		Audit:     memAudit{w}, Usage: &recUsage{}, Inbox: &recInbox{}, Log: log,
	}
	opt := Options{MaxConcurrent: 4, TasksDir: t.TempDir(), SessionPrefix: "pa-test-", HostdPath: "/usr/local/bin/hostd",
		HookURL: "http://127.0.0.1:1", PollInterval: time.Hour}
	for _, f := range edit {
		f(&d, &opt)
	}
	return NewManager(d, opt)
}

// Accessors from a manager built by newTestManager to its fakes.

func worldOf(m *Manager) *world                 { return m.d.Tasks.(memTasks).w }
func busOf(m *Manager) *event.Bus               { return m.d.Events.(*event.Bus) }
func runnerOf(m *Manager) *fakeRunner           { return m.d.Runner.(*fakeRunner) }
func usageOf(m *Manager) *recUsage              { return m.d.Usage.(*recUsage) }
func approvalsOf(m *Manager) *approval.Manager  { return m.d.Approvals.(*approval.Manager) }
func inboxOf(m *Manager) *recInbox              { return m.d.Inbox.(*recInbox) }
func wsOf(m *Manager) *workspace.Manager        { return m.d.Workspace.(*workspace.Manager) }
func providersOf(m *Manager) *fakeProviders     { return m.d.Providers.(*fakeProviders) }
func fakeWorkspaceOf(m *Manager) *fakeWorkspace { return m.d.Workspace.(*fakeWorkspace) }

// putTask stores t as it is.
func (w *world) putTask(t domain.Task) {
	w.mu.Lock()
	w.tasks[t.ID] = t
	w.mu.Unlock()
}

// task returns the stored task.
func (w *world) task(id string) domain.Task {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.tasks[id]
}

// editTask changes a stored task in place.
func (w *world) editTask(id string, f func(*domain.Task)) {
	w.mu.Lock()
	t := w.tasks[id]
	f(&t)
	w.tasks[id] = t
	w.mu.Unlock()
}

func (w *world) putSession(s domain.AgentSession) {
	w.mu.Lock()
	w.sessions[s.ID] = s
	w.mu.Unlock()
}

func (w *world) session(id string) domain.AgentSession {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.sessions[id]
}

// checkRows returns the task's stored check runs, oldest record first.
func (w *world) checkRows(taskID string) []domain.CheckRun {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []domain.CheckRun
	for _, c := range w.checks {
		if c.TaskID == taskID {
			out = append(out, c)
		}
	}
	return out
}

func (w *world) editChecks(f func(*domain.CheckRun)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range w.checks {
		f(&w.checks[i])
	}
}

func (w *world) approval(id string) domain.ApprovalRequest {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.approvals[id]
}

// auditsOf returns the recorded audit entries with the given action.
func (w *world) auditsOf(action string) []auditEntry {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []auditEntry
	for _, a := range w.audits {
		if a.Action == action {
			out = append(out, a)
		}
	}
	return out
}

// eventTypes returns the types of the task's stored events, in seq order.
func (w *world) eventTypes(taskID string) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []string
	for _, e := range w.events {
		if e.TaskID == taskID {
			out = append(out, e.Type)
		}
	}
	return out
}
