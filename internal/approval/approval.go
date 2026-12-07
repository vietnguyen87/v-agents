// Package approval manages human approval requests raised by agents.
//
// A request is "approved" only when the decision was handed to the provider's own
// approval mechanism (a hook waiting for the answer). If nothing is waiting any
// more, a decision is refused rather than pretending it took effect.
package approval

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"personal-ai-workspace/internal/storage"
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
	// Settled: the request was answered elsewhere (the agent's terminal prompt), so the
	// hook gives no answer of its own.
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
type Manager struct {
	db      *gorm.DB
	timeout time.Duration

	mu      sync.Mutex
	waiters map[string]chan Decision
}

func NewManager(db *gorm.DB, timeout time.Duration) *Manager {
	return &Manager{db: db, timeout: timeout, waiters: map[string]chan Decision{}}
}

// Timeout is how long a request stays open.
func (m *Manager) Timeout() time.Duration { return m.timeout }

// Create stores a pending request and registers a waiter for its decision.
func (m *Manager) Create(r Request) (storage.ApprovalRequest, <-chan Decision, error) {
	if r.TaskID == "" || r.Action == "" {
		return storage.ApprovalRequest{}, nil, errors.New("approval request needs a task and an action")
	}
	// No HTML escaping: "&&" would grow sixfold and count against the limit.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(r.ToolInput)
	input := strings.TrimSuffix(buf.String(), "\n")
	target := TargetFor(r.Action, r.ToolInput)
	now := time.Now().UTC()
	rec := storage.ApprovalRequest{
		ID: uuid.NewString(), TaskID: r.TaskID, SessionID: r.SessionID, Provider: r.Provider,
		Action: truncate(r.Action, 100), Target: truncate(target, maxStored),
		Reason: truncate(r.Reason, 500), RiskLevel: riskOf(r.Action, r.ToolInput),
		ToolInput: truncate(input, maxStored), InputCut: len(target) > maxStored,
		Status: storage.ApprovalPending, CreatedAt: now, ExpiresAt: now.Add(m.timeout),
	}
	if err := m.db.Create(&rec).Error; err != nil {
		return rec, nil, err
	}
	decorate(&rec)
	ch := make(chan Decision, 1)
	m.mu.Lock()
	m.waiters[rec.ID] = ch
	m.mu.Unlock()
	return rec, ch, nil
}

// Expire marks a still-pending request expired and drops its waiter.
// It reports whether the request was still pending.
func (m *Manager) Expire(id, note string) bool {
	return m.closeWaiting(id, storage.ApprovalExpired, note)
}

// AnsweredElsewhere marks a still-pending request answered when its hook stopped waiting
// (the agent killed it after the user answered or interrupted in the terminal).
// It reports whether the request was still pending.
func (m *Manager) AnsweredElsewhere(id, note string) bool {
	return m.closeWaiting(id, storage.ApprovalAnswered, note)
}

func (m *Manager) closeWaiting(id string, status storage.ApprovalStatus, note string) bool {
	m.mu.Lock()
	delete(m.waiters, id)
	m.mu.Unlock()
	res := m.db.Model(&storage.ApprovalRequest{}).Where("id = ? AND status = ?", id, storage.ApprovalPending).
		Updates(map[string]any{"status": status, "decision_note": note, "decided_at": time.Now().UTC()})
	return res.RowsAffected == 1
}

// Response is a client's answer to a request.
type Response struct {
	ID      string
	TaskID  string // must match the request's task
	Approve bool
	Note    string
}

// Decide validates and applies a response, delivering it to the waiting hook.
func (m *Manager) Decide(resp Response) (storage.ApprovalRequest, error) {
	rec, err := m.pending(resp.ID, resp.TaskID)
	if err != nil {
		return rec, err
	}
	if resp.Approve && rec.Action == AskUserQuestion {
		return rec, ErrAnswerRequired
	}
	if resp.Approve && rec.InputCut {
		return rec, ErrNotReviewable
	}
	status := storage.ApprovalRejected
	if resp.Approve {
		status = storage.ApprovalApproved
	}
	err = m.deliver(&rec, status, resp.Note, Decision{Allow: resp.Approve, Message: resp.Note})
	return rec, err
}

// Answer validates the user's answers to a pending AskUserQuestion and delivers them to
// the waiting hook. answers is keyed by question text; every question needs one answer
// (an option label, labels joined with ", " for multi-select, or the user's own text).
func (m *Manager) Answer(id, taskID string, answers map[string]string) (storage.ApprovalRequest, error) {
	rec, err := m.pending(id, taskID)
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
	err = m.deliver(&rec, storage.ApprovalAnswered, "answered from the phone", Decision{Allow: true, Answers: clean})
	return rec, err
}

// pending loads a request that can still take a decision.
func (m *Manager) pending(id, taskID string) (storage.ApprovalRequest, error) {
	var rec storage.ApprovalRequest
	if err := m.db.First(&rec, "id = ?", id).Error; err != nil {
		return rec, ErrNotFound
	}
	if taskID == "" || taskID != rec.TaskID {
		return rec, ErrMismatch
	}
	switch rec.Status {
	case storage.ApprovalPending:
	case storage.ApprovalExpired:
		return rec, ErrExpired
	default:
		return rec, ErrDuplicate
	}
	if time.Now().UTC().After(rec.ExpiresAt) {
		m.Expire(rec.ID, "expired before a decision")
		return rec, ErrExpired
	}
	return rec, nil
}

// deliver stores the outcome and hands the decision to the waiting hook. The status
// update only succeeds while the request is pending, so a decision is delivered once.
func (m *Manager) deliver(rec *storage.ApprovalRequest, status storage.ApprovalStatus, note string, d Decision) error {
	m.mu.Lock()
	ch, waiting := m.waiters[rec.ID]
	m.mu.Unlock()
	if !waiting {
		m.Expire(rec.ID, "provider no longer waiting")
		return ErrNotWaiting
	}
	now := time.Now().UTC()
	res := m.db.Model(&storage.ApprovalRequest{}).Where("id = ? AND status = ?", rec.ID, storage.ApprovalPending).
		Updates(map[string]any{"status": status, "decision_note": truncate(note, 500), "decided_at": now})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected != 1 {
		return ErrDuplicate // lost a race with another decision
	}
	m.mu.Lock()
	delete(m.waiters, rec.ID)
	m.mu.Unlock()
	ch <- d
	rec.Status, rec.DecidedAt, rec.DecisionNote = status, &now, note
	decorate(rec)
	return nil
}

// CloseAnswered closes the task's oldest pending request for the same action and target as
// a tool call that already ran: the user answered the agent's own prompt in the terminal
// first. Only one is closed, since one call answers one prompt. Its hook is released with
// no answer. Returns the closed request, if any.
func (m *Manager) CloseAnswered(taskID, action, target, note string) []storage.ApprovalRequest {
	var open []storage.ApprovalRequest
	m.db.Where("task_id = ? AND action = ? AND target = ? AND status = ?", taskID, truncate(action, 100),
		truncate(target, maxStored), storage.ApprovalPending).Order("created_at ASC").Limit(1).Find(&open)
	var closed []storage.ApprovalRequest
	for _, rec := range open {
		now := time.Now().UTC()
		res := m.db.Model(&storage.ApprovalRequest{}).Where("id = ? AND status = ?", rec.ID, storage.ApprovalPending).
			Updates(map[string]any{"status": storage.ApprovalAnswered, "decision_note": note, "decided_at": now})
		if res.RowsAffected != 1 {
			continue // decided meanwhile
		}
		m.mu.Lock()
		ch, ok := m.waiters[rec.ID]
		delete(m.waiters, rec.ID)
		m.mu.Unlock()
		if ok {
			ch <- Decision{Settled: true}
		}
		rec.Status, rec.DecidedAt, rec.DecisionNote = storage.ApprovalAnswered, &now, note
		decorate(&rec)
		closed = append(closed, rec)
	}
	return closed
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
func (m *Manager) CancelForTask(taskID, note string) {
	var pending []storage.ApprovalRequest
	m.db.Where("task_id = ? AND status = ?", taskID, storage.ApprovalPending).Find(&pending)
	for _, p := range pending {
		m.mu.Lock()
		ch, ok := m.waiters[p.ID]
		delete(m.waiters, p.ID)
		m.mu.Unlock()
		res := m.db.Model(&storage.ApprovalRequest{}).Where("id = ? AND status = ?", p.ID, storage.ApprovalPending).
			Updates(map[string]any{"status": storage.ApprovalCancelled, "decision_note": note, "decided_at": time.Now().UTC()})
		// A decision that won the race sends on this channel; closing it then would panic.
		if ok && res.RowsAffected == 1 {
			close(ch)
		}
	}
}

// ExpireAllPending is used at startup: no hook from before a restart is still waiting.
func (m *Manager) ExpireAllPending(note string) int64 {
	res := m.db.Model(&storage.ApprovalRequest{}).Where("status = ?", storage.ApprovalPending).
		Updates(map[string]any{"status": storage.ApprovalExpired, "decision_note": note, "decided_at": time.Now().UTC()})
	return res.RowsAffected
}

// List returns requests, newest first, optionally filtered by status and task.
func (m *Manager) List(status, taskID string, limit int) ([]storage.ApprovalRequest, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	tx := m.db.Model(&storage.ApprovalRequest{})
	if status != "" {
		tx = tx.Where("status = ?", status)
	}
	if taskID != "" {
		tx = tx.Where("task_id = ?", taskID)
	}
	var out []storage.ApprovalRequest
	err := tx.Order("created_at DESC").Limit(limit).Find(&out).Error
	for i := range out {
		decorate(&out[i])
	}
	return out, err
}

// ByIDs returns the listed requests of any status, decorated and keyed by id. Unknown ids
// are absent.
func (m *Manager) ByIDs(ids []string) (map[string]storage.ApprovalRequest, error) {
	out := map[string]storage.ApprovalRequest{}
	if len(ids) == 0 {
		return out, nil
	}
	var rs []storage.ApprovalRequest
	if err := m.db.Where("id IN ?", ids).Find(&rs).Error; err != nil {
		return nil, err
	}
	for i := range rs {
		decorate(&rs[i])
		out[rs[i].ID] = rs[i]
	}
	return out, nil
}

// decorate fills the derived fields clients use to show a request.
func decorate(rec *storage.ApprovalRequest) {
	rec.TargetShown = Visible(rec.Target)
	rec.InboxFit = rec.Action != AskUserQuestion && !rec.InputCut && !strings.ContainsAny(rec.Target, "\n\r") &&
		utf8.RuneCountInString(rec.Target) <= inboxWidth && !Invisible(rec.Target)
}

// PendingForTask reports whether a task has an open structured approval.
func (m *Manager) PendingForTask(taskID string) bool {
	var n int64
	m.db.Model(&storage.ApprovalRequest{}).Where("task_id = ? AND status = ?", taskID, storage.ApprovalPending).Count(&n)
	return n > 0
}

var highRisk = regexp.MustCompile(`(?i)(\brm\s+-[a-z]*[rf]|\bsudo\b|\bgit\s+push\b|--force\b|\bgit\s+reset\s+--hard|\bdrop\s+(table|database)\b|\bkubectl\b|\bterraform\s+(apply|destroy)|\bchmod\s+-R|\bmkfs|\bdd\s+if=|curl[^|]*\|\s*(ba)?sh|\bssh\b|\bscp\b|\.env\b|credentials|secret|id_rsa|\bmerge\b)`)

// inboxWidth is the longest target the Inbox shows whole on one line.
const inboxWidth = 120

// Risk classifies a requested action as low, medium or high. Besides known dangerous
// commands, anything hard to read in full on a phone is high: several lines, more than
// 200 characters, characters that render as nothing or reorder text, or a long run of
// spaces that can push the rest of a command out of view.
func Risk(action string, input map[string]any) string {
	target := Target(input)
	if highRisk.MatchString(action+" "+target) || strings.ContainsAny(target, "\n\r") ||
		utf8.RuneCountInString(target) > 200 || Invisible(target) || strings.Contains(target, "        ") {
		return "high"
	}
	switch strings.ToLower(action) {
	case "bash", "shell", "exec", "write", "edit", "multiedit", "notebookedit", "webfetch", "apply_patch": // apply_patch: Codex file edits
		return "medium"
	}
	return "low"
}

// riskOf is Risk, except that answering an agent question runs nothing: always low.
func riskOf(action string, input map[string]any) string {
	if action == AskUserQuestion {
		return "low"
	}
	return Risk(action, input)
}

// TargetFor is the target the user reviews for an action. An AskUserQuestion's target is its
// question texts, so the same call after it ran (its input then also holds the answers)
// yields the same target. Only that tool gets this: in any other tool's input a "questions"
// field is model-controlled text that must not stand in for what the tool does.
func TargetFor(action string, input map[string]any) string {
	if action == AskUserQuestion {
		qs, _ := input["questions"].([]any)
		texts := make([]string, 0, len(qs))
		for _, q := range qs {
			if m, ok := q.(map[string]any); ok {
				if s, ok := m["question"].(string); ok {
					texts = append(texts, s)
				}
			}
		}
		if len(texts) > 0 {
			return strings.Join(texts, " / ")
		}
	}
	return Target(input)
}

// Target extracts the most meaningful resource description from tool input.
func Target(input map[string]any) string {
	for _, k := range []string{"command", "file_path", "path", "url", "pattern", "notebook_path"} {
		if v, ok := input[k].(string); ok && v != "" {
			return v
		}
	}
	if len(input) == 0 {
		return ""
	}
	raw, _ := json.Marshal(input)
	return string(raw)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// Describe renders a one-line summary for notifications: invisible characters as markers,
// line breaks as ⏎, cut at inboxWidth characters.
func Describe(rec storage.ApprovalRequest) string {
	t := []rune(strings.ReplaceAll(Visible(rec.Target), "\n", "⏎"))
	s := string(t)
	if len(t) > inboxWidth {
		s = string(t[:inboxWidth]) + "…"
	}
	if rec.Action == AskUserQuestion {
		return fmt.Sprintf("%s asks: %s", rec.Provider, s)
	}
	return fmt.Sprintf("%s wants to run %s: %s (risk %s)", rec.Provider, rec.Action, s, rec.RiskLevel)
}

// hidden reports characters a reader cannot see as what they are: everything that is not
// graphic (control characters except newline, format characters such as bidi overrides,
// isolates, zero-width space and joiners, word joiner, BOM and tags, private-use and
// unassigned code points, line and paragraph separators), spaces other than the plain
// space, default-ignorable fillers that render blank, variation selectors, the braille
// blank and bytes that are not UTF-8.
func hidden(r rune) bool {
	switch {
	case r == '\n' || r == ' ':
		return false
	case r == utf8.RuneError, r == 0x2800, !unicode.IsGraphic(r), unicode.Is(unicode.Zs, r),
		unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r), unicode.Is(unicode.Variation_Selector, r):
		return true
	}
	return false
}

// Invisible reports whether s holds a character that does not show as itself.
func Invisible(s string) bool {
	return strings.IndexFunc(s, hidden) >= 0
}

// Visible returns s with every hidden character replaced by a marker (⟨TAB⟩, ⟨CR⟩,
// ⟨U+202E⟩); newlines and spaces are kept. A literal ⟨ is written as ⟨U+27E8⟩, so text in
// the command cannot pose as a marker.
func Visible(s string) string {
	if !Invisible(s) && !strings.ContainsRune(s, '⟨') {
		return s
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\t':
			b.WriteString("⟨TAB⟩")
		case r == '\r':
			b.WriteString("⟨CR⟩")
		case hidden(r) || r == '⟨':
			fmt.Fprintf(&b, "⟨U+%04X⟩", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
