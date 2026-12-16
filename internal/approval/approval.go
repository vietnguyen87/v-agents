// Package approval manages human approval requests raised by agents.
//
// A request is "approved" only when the decision was handed to the provider's own
// approval mechanism (a hook waiting for the answer). If nothing is waiting any
// more, a decision is refused rather than pretending it took effect.
//
// The Manager holds the rules (validation, expiry, first answer wins) and the in-memory
// waiters. Requests are stored through a Repository; time comes from a domain.Clock.
package approval

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

var (
	ErrNotFound   = errors.New("approval request not found")
	ErrDuplicate  = errors.New("approval request was already decided")
	ErrExpired    = errors.New("approval request has expired; answer the prompt in the terminal")
	ErrMismatch   = errors.New("approval response does not match the pending request")
	ErrNotWaiting = errors.New("the agent is no longer waiting for this approval; answer the prompt in the terminal")
	// ErrNotReviewable refuses an approval whose target (the command, path or URL the phone
	// shows) was stored cut: the phone never showed all of it. Rejecting it is still allowed.
	ErrNotReviewable = errors.New("too long to review on the phone: reject it here, or answer the agent's prompt in the terminal")
	// ErrAnswerRequired refuses a plain approve of an agent question: Claude ignores an
	// "allow" that carries no answers, so it would be reported as delivered for nothing.
	ErrAnswerRequired = errors.New("this is a question from the agent: choose an answer instead of approving")
	ErrBadAnswer      = errors.New("invalid answer")
	// ErrUnavailable means the request could not be read or its decision stored (e.g. the
	// database is locked). Nothing changed and the hook was not told: trying again is safe.
	// The cause is logged, not returned.
	ErrUnavailable = errors.New("approval store unavailable; try again")
)

// AskUserQuestion is Claude's multiple-choice question tool. It reaches hostd as a
// permission request; the user answers it instead of approving it.
const AskUserQuestion = "AskUserQuestion"

// maxAnswer caps one answer (an option label or the user's own text), in characters.
const maxAnswer = 2000

// maxStored is how much of a request's tool input and of its target is kept. A longer
// target is stored cut and marked InputCut. A longer tool input alone (e.g. the content of
// a Write, which the phone does not show anyway) is cut without the mark.
const maxStored = 8000

// Decision delivered to the waiting provider hook.
type Decision struct {
	Allow   bool
	Message string
	// Answers to an AskUserQuestion, keyed by question text (multi-select labels joined
	// with ", "). Set only with Allow.
	Answers map[string]string
	// Settled: the request was closed without an answer for the hook (answered in the
	// agent's terminal prompt, or expired), so the hook gives no answer of its own.
	Settled bool
}

// Request describes an action an agent wants to perform.
type Request struct {
	TaskID    string
	SessionID string
	Provider  string
	Action    string         // tool or action name, e.g. "Bash"
	ToolInput map[string]any // provider-supplied parameters (untrusted)
	Reason    string
}

// Manager stores requests and connects decisions to waiting hooks.
//
// Every call that closes a request first changes its row conditionally (pending → X),
// and only the call that changed it removes the waiter and signals it: a value, or a
// closed channel for a cancel. So a hook hears exactly one outcome, the stored one, and
// nothing sends on a closed channel.
type Manager struct {
	repo    Repository
	now     domain.Clock
	timeout time.Duration
	log     *slog.Logger

	mu      sync.Mutex
	waiters map[string]chan Decision
}

// NewManager returns a Manager on repo. Store failures that the caller cannot act on
// (closing, cancelling, expiring) are logged as warnings on log.
func NewManager(repo Repository, now domain.Clock, timeout time.Duration, log *slog.Logger) *Manager {
	return &Manager{repo: repo, now: now, timeout: timeout, log: log, waiters: map[string]chan Decision{}}
}

// storeFailed logs a store error that would otherwise be dropped. Losing a race is not an
// error and never reaches here.
func (m *Manager) storeFailed(what string, err error, attrs ...any) {
	m.log.Warn("approval: "+what+" failed", append(attrs, "err", err)...)
}

// Timeout is how long a request stays open.
func (m *Manager) Timeout() time.Duration { return m.timeout }

// Create stores a pending request and registers a waiter for its decision.
func (m *Manager) Create(ctx context.Context, r Request) (domain.ApprovalRequest, <-chan Decision, error) {
	if r.TaskID == "" || r.Action == "" {
		return domain.ApprovalRequest{}, nil, errors.New("approval request needs a task and an action")
	}
	// No HTML escaping: "&&" would grow sixfold and count against the limit.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(r.ToolInput)
	input := strings.TrimSuffix(buf.String(), "\n")
	target := TargetFor(r.Action, r.ToolInput)
	now := m.now()
	rec := domain.ApprovalRequest{
		ID: uuid.NewString(), TaskID: r.TaskID, SessionID: r.SessionID, Provider: r.Provider,
		Action: truncate(r.Action, 100), Target: truncate(target, maxStored),
		Reason: truncate(r.Reason, 500), RiskLevel: riskOf(r.Action, r.ToolInput),
		ToolInput: truncate(input, maxStored), InputCut: len(target) > maxStored,
		Status: domain.ApprovalPending, CreatedAt: now, ExpiresAt: now.Add(m.timeout),
	}
	if err := m.repo.Insert(ctx, rec); err != nil {
		return rec, nil, err
	}
	decorate(&rec)
	ch := make(chan Decision, 1)
	m.mu.Lock()
	m.waiters[rec.ID] = ch
	m.mu.Unlock()
	return rec, ch, nil
}

// Expire marks a still-pending request expired and releases its waiter with no answer.
// It reports whether the request was still pending.
func (m *Manager) Expire(ctx context.Context, id, note string) bool {
	return m.closeWaiting(ctx, id, domain.ApprovalExpired, note)
}

// AnsweredElsewhere marks a still-pending request answered when its hook stopped waiting
// (the agent killed it after the user answered or interrupted in the terminal).
// It reports whether the request was still pending.
func (m *Manager) AnsweredElsewhere(ctx context.Context, id, note string) bool {
	return m.closeWaiting(ctx, id, domain.ApprovalAnswered, note)
}

// closeWaiting closes the request if it is still pending and then releases its waiter,
// if any, with no answer. A failed write counts as not pending, and the waiter is left to
// whichever call did change the row.
func (m *Manager) closeWaiting(ctx context.Context, id string, status domain.ApprovalStatus, note string) bool {
	changed, err := m.repo.SetStatus(ctx, id, domain.ApprovalPending, status, note, m.now())
	if err != nil {
		m.storeFailed("marking request "+string(status), err, "id", id)
	}
	if !changed {
		return false
	}
	if ch, ok := m.takeWaiter(id); ok {
		ch <- Decision{Settled: true}
	}
	return true
}

// Release drops the waiter of request id without touching the request. The hook calls it
// when it stops listening, whatever happened: a waiter left behind (e.g. after a failed
// write) would let a later decision be reported as delivered to nobody. The request then
// refuses decisions with ErrNotWaiting.
func (m *Manager) Release(id string) { m.takeWaiter(id) }

// takeWaiter removes and returns the waiter of request id. Only the call that changed the
// request's row may take it.
func (m *Manager) takeWaiter(id string) (chan Decision, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	ch, ok := m.waiters[id]
	delete(m.waiters, id)
	return ch, ok
}

// Response is a client's answer to a request.
type Response struct {
	ID      string
	TaskID  string // must match the request's task
	Approve bool
	Note    string
}

// Decide validates and applies a response, delivering it to the waiting hook.
func (m *Manager) Decide(ctx context.Context, resp Response) (domain.ApprovalRequest, error) {
	rec, err := m.pending(ctx, resp.ID, resp.TaskID)
	if err != nil {
		return rec, err
	}
	if resp.Approve && rec.Action == AskUserQuestion {
		return rec, ErrAnswerRequired
	}
	if resp.Approve && rec.InputCut {
		return rec, ErrNotReviewable
	}
	status := domain.ApprovalRejected
	if resp.Approve {
		status = domain.ApprovalApproved
	}
	err = m.deliver(ctx, &rec, status, resp.Note, Decision{Allow: resp.Approve, Message: resp.Note})
	return rec, err
}

// Answer validates the user's answers to a pending AskUserQuestion and delivers them to
// the waiting hook. answers is keyed by question text; every question needs one answer
// (an option label, labels joined with ", " for multi-select, or the user's own text).
func (m *Manager) Answer(ctx context.Context, id, taskID string, answers map[string]string) (domain.ApprovalRequest, error) {
	rec, err := m.pending(ctx, id, taskID)
	if err != nil {
		return rec, err
	}
	if rec.Action != AskUserQuestion {
		return rec, fmt.Errorf("%w: this request is not a question", ErrBadAnswer)
	}
	qs, err := Questions(rec.ToolInput)
	if err != nil || rec.InputCut {
		return rec, ErrNotReviewable
	}
	clean, err := checkAnswers(qs, answers)
	if err != nil {
		return rec, err
	}
	err = m.deliver(ctx, &rec, domain.ApprovalAnswered, "answered from the phone", Decision{Allow: true, Answers: clean})
	return rec, err
}

// pending loads a request that can still take a decision.
func (m *Manager) pending(ctx context.Context, id, taskID string) (domain.ApprovalRequest, error) {
	rec, ok, err := m.repo.Get(ctx, id)
	if err != nil {
		m.storeFailed("reading request", err, "id", id)
		return rec, ErrUnavailable
	}
	if !ok {
		return rec, ErrNotFound
	}
	if taskID == "" || taskID != rec.TaskID {
		return rec, ErrMismatch
	}
	switch rec.Status {
	case domain.ApprovalPending:
	case domain.ApprovalExpired:
		return rec, ErrExpired
	default:
		return rec, ErrDuplicate
	}
	if m.now().After(rec.ExpiresAt) {
		m.Expire(ctx, rec.ID, "expired before a decision")
		return rec, ErrExpired
	}
	return rec, nil
}

// deliver stores the outcome, then hands the decision to the waiting hook. The status
// update only succeeds while the request is pending, so of two racing decisions only the
// one that changed the row signals the hook: keep the update before the send.
func (m *Manager) deliver(ctx context.Context, rec *domain.ApprovalRequest, status domain.ApprovalStatus, note string, d Decision) error {
	m.mu.Lock()
	ch, waiting := m.waiters[rec.ID]
	m.mu.Unlock()
	if !waiting {
		m.Expire(ctx, rec.ID, "provider no longer waiting")
		return ErrNotWaiting
	}
	now := m.now()
	changed, err := m.repo.SetStatus(ctx, rec.ID, domain.ApprovalPending, status, truncate(note, 500), now)
	if err != nil {
		m.storeFailed("storing decision", err, "id", rec.ID)
		return ErrUnavailable
	}
	if !changed {
		return ErrDuplicate // lost a race with another decision
	}
	m.takeWaiter(rec.ID)
	ch <- d
	rec.Status, rec.DecidedAt, rec.DecisionNote = status, &now, note
	decorate(rec)
	return nil
}

// CloseAnswered closes the task's oldest pending request for the same action and target as
// a tool call that already ran: the user answered the agent's own prompt in the terminal
// first. Only one is closed, since one call answers one prompt. Its hook is released with
// no answer. Returns the closed request, if any.
func (m *Manager) CloseAnswered(ctx context.Context, taskID, action, target, note string) []domain.ApprovalRequest {
	open, err := m.repo.PendingForTask(ctx, taskID)
	if err != nil {
		m.storeFailed("listing pending requests", err, "task", taskID)
	}
	action, target = truncate(action, 100), truncate(target, maxStored)
	for _, rec := range open {
		if rec.Action != action || rec.Target != target {
			continue
		}
		now := m.now()
		changed, err := m.repo.SetStatus(ctx, rec.ID, domain.ApprovalPending, domain.ApprovalAnswered, note, now)
		if err != nil {
			m.storeFailed("closing request answered in the terminal", err, "id", rec.ID)
		}
		if !changed {
			return nil // decided meanwhile, or the write failed
		}
		if ch, ok := m.takeWaiter(rec.ID); ok {
			ch <- Decision{Settled: true}
		}
		rec.Status, rec.DecidedAt, rec.DecisionNote = domain.ApprovalAnswered, &now, note
		decorate(&rec)
		return []domain.ApprovalRequest{rec}
	}
	return nil
}

// Question is one question of an AskUserQuestion, as Claude sends it.
type Question struct {
	Question    string   `json:"question"`
	Header      string   `json:"header"`
	Options     []Option `json:"options"`
	MultiSelect bool     `json:"multiSelect"`
}

// Option is one choice of a Question.
type Option struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

// Questions parses the questions of a stored AskUserQuestion input. It fails on input that
// was cut or holds no question, so a request is only answerable when shown whole.
func Questions(toolInput string) ([]Question, error) {
	var in struct {
		Questions []Question `json:"questions"`
	}
	if err := json.Unmarshal([]byte(toolInput), &in); err != nil {
		return nil, err
	}
	if len(in.Questions) == 0 {
		return nil, errors.New("no questions")
	}
	return in.Questions, nil
}

// checkAnswers requires exactly one non-empty answer per question, keyed by the exact
// question text: Claude silently drops a missing answer, so it is refused here.
func checkAnswers(qs []Question, answers map[string]string) (map[string]string, error) {
	out := map[string]string{}
	for _, q := range qs {
		if strings.TrimSpace(q.Question) == "" {
			return nil, fmt.Errorf("%w: a question has no text; answer it in the terminal", ErrBadAnswer)
		}
		if _, dup := out[q.Question]; dup {
			return nil, fmt.Errorf("%w: two questions have the same text; answer them in the terminal", ErrBadAnswer)
		}
		v := strings.TrimSpace(answers[q.Question])
		if v == "" {
			return nil, fmt.Errorf("%w: no answer to %q", ErrBadAnswer, q.Question)
		}
		if utf8.RuneCountInString(v) > maxAnswer {
			return nil, fmt.Errorf("%w: the answer to %q is longer than %d characters", ErrBadAnswer, q.Question, maxAnswer)
		}
		out[q.Question] = v
	}
	if len(answers) != len(out) {
		return nil, fmt.Errorf("%w: answers name a question that was not asked", ErrBadAnswer)
	}
	return out, nil
}

// CancelForTask closes every pending request of a task (task cancelled or ended).
func (m *Manager) CancelForTask(ctx context.Context, taskID, note string) {
	pending, err := m.repo.PendingForTask(ctx, taskID)
	if err != nil {
		m.storeFailed("listing pending requests", err, "task", taskID)
	}
	for _, p := range pending {
		changed, err := m.repo.SetStatus(ctx, p.ID, domain.ApprovalPending, domain.ApprovalCancelled, note, m.now())
		if err != nil {
			m.storeFailed("cancelling request", err, "id", p.ID)
		}
		if !changed {
			continue // decided meanwhile: that call signals the hook
		}
		if ch, ok := m.takeWaiter(p.ID); ok {
			close(ch)
		}
	}
}

// ExpireAllPending is used at startup: no hook from before a restart is still waiting.
func (m *Manager) ExpireAllPending(ctx context.Context, note string) int64 {
	n, err := m.repo.ExpireAllPending(ctx, note, m.now())
	if err != nil {
		m.storeFailed("expiring all pending requests", err)
	}
	return n
}

// List returns requests, newest first, optionally filtered by status and task.
func (m *Manager) List(ctx context.Context, status, taskID string, limit int) ([]domain.ApprovalRequest, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	out, err := m.repo.List(ctx, Filter{Status: domain.ApprovalStatus(status), TaskID: taskID, Limit: limit})
	for i := range out {
		decorate(&out[i])
	}
	return out, err
}

// ByIDs returns the listed requests of any status, decorated and keyed by id. Unknown ids
// are absent.
func (m *Manager) ByIDs(ctx context.Context, ids []string) (map[string]domain.ApprovalRequest, error) {
	out := map[string]domain.ApprovalRequest{}
	if len(ids) == 0 {
		return out, nil
	}
	rs, err := m.repo.ByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for i := range rs {
		decorate(&rs[i])
		out[rs[i].ID] = rs[i]
	}
	return out, nil
}

// PendingForTask reports whether a task has an open structured approval. A failed read
// counts as none.
func (m *Manager) PendingForTask(ctx context.Context, taskID string) bool {
	open, err := m.repo.PendingForTask(ctx, taskID)
	if err != nil {
		m.storeFailed("listing pending requests", err, "task", taskID)
	}
	return len(open) > 0
}
