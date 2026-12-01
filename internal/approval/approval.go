// Package approval manages human approval requests raised by agents.
//
// A request is "approved" only when the decision was handed to the provider's own
// approval mechanism (a hook waiting for the answer). If nothing is waiting any
// more, a decision is refused rather than pretending it took effect.
package approval

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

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
)

// Decision delivered to the waiting provider hook.
type Decision struct {
	Allow   bool
	Message string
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
	input, _ := json.Marshal(r.ToolInput)
	now := time.Now().UTC()
	rec := storage.ApprovalRequest{
		ID: uuid.NewString(), TaskID: r.TaskID, SessionID: r.SessionID, Provider: r.Provider,
		Action: truncate(r.Action, 100), Target: truncate(Target(r.ToolInput), 500),
		Reason: truncate(r.Reason, 500), RiskLevel: Risk(r.Action, r.ToolInput),
		ToolInput: truncate(string(input), 8000), Status: storage.ApprovalPending,
		CreatedAt: now, ExpiresAt: now.Add(m.timeout),
	}
	if err := m.db.Create(&rec).Error; err != nil {
		return rec, nil, err
	}
	ch := make(chan Decision, 1)
	m.mu.Lock()
	m.waiters[rec.ID] = ch
	m.mu.Unlock()
	return rec, ch, nil
}

// Expire marks a still-pending request expired and drops its waiter.
// It reports whether the request was still pending.
func (m *Manager) Expire(id, note string) bool {
	m.mu.Lock()
	delete(m.waiters, id)
	m.mu.Unlock()
	res := m.db.Model(&storage.ApprovalRequest{}).Where("id = ? AND status = ?", id, storage.ApprovalPending).
		Updates(map[string]any{"status": storage.ApprovalExpired, "decision_note": note, "decided_at": time.Now().UTC()})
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
	var rec storage.ApprovalRequest
	if err := m.db.First(&rec, "id = ?", resp.ID).Error; err != nil {
		return rec, ErrNotFound
	}
	if resp.TaskID == "" || resp.TaskID != rec.TaskID {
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
	m.mu.Lock()
	ch, waiting := m.waiters[rec.ID]
	m.mu.Unlock()
	if !waiting {
		m.Expire(rec.ID, "provider no longer waiting")
		return rec, ErrNotWaiting
	}
	status := storage.ApprovalRejected
	if resp.Approve {
		status = storage.ApprovalApproved
	}
	now := time.Now().UTC()
	res := m.db.Model(&storage.ApprovalRequest{}).Where("id = ? AND status = ?", rec.ID, storage.ApprovalPending).
		Updates(map[string]any{"status": status, "decision_note": truncate(resp.Note, 500), "decided_at": now})
	if res.Error != nil {
		return rec, res.Error
	}
	if res.RowsAffected != 1 {
		return rec, ErrDuplicate // lost a race with another decision
	}
	m.mu.Lock()
	delete(m.waiters, rec.ID)
	m.mu.Unlock()
	ch <- Decision{Allow: resp.Approve, Message: resp.Note}
	rec.Status, rec.DecidedAt, rec.DecisionNote = status, &now, resp.Note
	return rec, nil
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
		m.db.Model(&storage.ApprovalRequest{}).Where("id = ? AND status = ?", p.ID, storage.ApprovalPending).
			Updates(map[string]any{"status": storage.ApprovalCancelled, "decision_note": note, "decided_at": time.Now().UTC()})
		if ok {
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
	return out, tx.Order("created_at DESC").Limit(limit).Find(&out).Error
}

// PendingForTask reports whether a task has an open structured approval.
func (m *Manager) PendingForTask(taskID string) bool {
	var n int64
	m.db.Model(&storage.ApprovalRequest{}).Where("task_id = ? AND status = ?", taskID, storage.ApprovalPending).Count(&n)
	return n > 0
}

var highRisk = regexp.MustCompile(`(?i)(\brm\s+-[a-z]*[rf]|\bsudo\b|\bgit\s+push\b|--force\b|\bgit\s+reset\s+--hard|\bdrop\s+(table|database)\b|\bkubectl\b|\bterraform\s+(apply|destroy)|\bchmod\s+-R|\bmkfs|\bdd\s+if=|curl[^|]*\|\s*(ba)?sh|\bssh\b|\bscp\b|\.env\b|credentials|secret|id_rsa|\bmerge\b)`)

// Risk classifies a requested action as low, medium or high.
func Risk(action string, input map[string]any) string {
	text := action + " " + Target(input)
	if highRisk.MatchString(text) {
		return "high"
	}
	switch strings.ToLower(action) {
	case "bash", "shell", "exec", "write", "edit", "multiedit", "notebookedit", "webfetch", "apply_patch": // apply_patch: Codex file edits
		return "medium"
	}
	return "low"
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

// Describe renders a one-line summary for notifications.
func Describe(rec storage.ApprovalRequest) string {
	t := rec.Target
	if len(t) > 120 {
		t = t[:120] + "…"
	}
	return fmt.Sprintf("%s wants to run %s: %s (risk %s)", rec.Provider, rec.Action, t, rec.RiskLevel)
}
