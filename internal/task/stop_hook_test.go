package task

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-ai-workspace/internal/agent"
	"personal-ai-workspace/internal/approval"
	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/notification"
	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/storage/sqlite"
	"personal-ai-workspace/internal/usage"
)

const testHookToken = "hook_test_token"

// newHookManager builds a manager with a real database, event bus and inbox, enough to
// drive HandleHook without tmux or providers.
func newHookManager(t *testing.T) (*Manager, *event.Bus, *notification.Inbox) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	bus := event.NewBus(sqlite.NewEventStore(db), sqlite.NewTxRunner(db), domain.SystemClock, log)
	inbox := notification.NewInbox(sqlite.NewNotificationRepo(db), domain.SystemClock, log)
	bus.AddProjector(inbox.Project)
	m := NewManager(db, bus, nil, nil, nil, approval.NewManager(sqlite.NewApprovalRepo(db), domain.SystemClock, time.Minute, log), usage.NewTracker(sqlite.NewUsageRepo(db), domain.SystemClock),
		security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, log), inbox, log, Options{})
	return m, bus, inbox
}

func addHookTask(t *testing.T, m *Manager, id string, status storage.TaskStatus) {
	t.Helper()
	now := time.Now().UTC()
	err := m.db.Create(&storage.Task{ID: id, Title: "T " + id, Provider: "claude", Category: "coding", Mode: agent.ModeInteractive,
		Status: status, SessionID: "s-" + id, HookTokenHash: security.HashSecret(testHookToken),
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now}).Error
	if err != nil {
		t.Fatal(err)
	}
}

func stop(t *testing.T, m *Manager, id string, payload map[string]any) {
	t.Helper()
	body, _ := json.Marshal(payload)
	if _, err := m.HandleHook(context.Background(), "claude", "Stop", id, testHookToken, body); err != nil {
		t.Fatal(err)
	}
}

func waitingEvents(t *testing.T, bus *event.Bus, id string) []domain.Event {
	t.Helper()
	all, err := bus.List(context.Background(), event.Query{})
	if err != nil {
		t.Fatal(err)
	}
	var out []domain.Event
	for _, e := range all {
		if e.Type == event.AgentWaitingInput && e.TaskID == id {
			out = append(out, e)
		}
	}
	return out
}

func TestStopKeepsRedactedCappedLastMessage(t *testing.T) {
	m, bus, inbox := newHookManager(t)
	addHookTask(t, m, "a", storage.StatusRunning)
	// The secret straddles the cut: redaction must run first, or a partial key would survive.
	secret := "sk-" + strings.Repeat("A", 40)
	msg := strings.Repeat("é", lastMessageMax-10) + " " + secret + " " + strings.Repeat("x", 100)
	stop(t, m, "a", map[string]any{"last_assistant_message": msg})

	evs := waitingEvents(t, bus, "a")
	if len(evs) != 1 {
		t.Fatalf("got %d waiting-for-input events, want 1", len(evs))
	}
	var p map[string]any
	json.Unmarshal([]byte(evs[0].Payload), &p)
	got, _ := p["last_message"].(string)
	if n := len([]rune(got)); n != lastMessageMax {
		t.Fatalf("last_message has %d characters, want %d", n, lastMessageMax)
	}
	if strings.Contains(got, "sk-") || !strings.Contains(got, "[RED") {
		t.Fatalf("secret not masked before the cut: …%s", string([]rune(got)[lastMessageMax-20:]))
	}
	if p["last_message_truncated"] != true {
		t.Fatalf("last_message_truncated = %v, want true", p["last_message_truncated"])
	}
	ns, _ := inbox.List(context.Background(), notification.Filter{TaskID: "a", Type: event.AgentWaitingInput})
	if len(ns) != 1 || ns[0].Detail != got {
		t.Fatalf("notification detail not copied from last_message (%d entries)", len(ns))
	}
}

func TestStopShortMessageIsNotTruncated(t *testing.T) {
	p := lastMessagePayload(map[string]any{"last_assistant_message": "  Done.\nShould I continue?\n"})
	if p["last_message"] != "Done.\nShould I continue?" {
		t.Fatalf("last_message = %q", p["last_message"])
	}
	if _, ok := p["last_message_truncated"]; ok {
		t.Fatal("short message marked truncated")
	}
}

func TestStopWithoutMessageAddsNothing(t *testing.T) {
	m, bus, inbox := newHookManager(t)
	addHookTask(t, m, "b", storage.StatusRunning)
	stop(t, m, "b", map[string]any{"last_assistant_message": "   "})

	evs := waitingEvents(t, bus, "b")
	if len(evs) != 1 {
		t.Fatalf("got %d waiting-for-input events, want 1", len(evs))
	}
	if strings.Contains(evs[0].Payload, "last_message") {
		t.Fatalf("payload has last_message for an empty reply: %s", evs[0].Payload)
	}
	ns, _ := inbox.List(context.Background(), notification.Filter{TaskID: "b"})
	if len(ns) != 1 || ns[0].Detail != "" {
		t.Fatalf("want one notification with empty detail, got %+v", ns)
	}
}

// Codex can end its turn while its approval request is still open. The task must then wait
// for input, or it shows "needs approval" with nothing to answer once the approval expires.
func TestStopWhileWaitingForApprovalWaitsForInput(t *testing.T) {
	m, bus, inbox := newHookManager(t)
	addHookTask(t, m, "c", storage.StatusRunning)
	aid, out := permission(t, context.Background(), m, "c",
		map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "git commit -m demo"}})
	if got, _ := m.Get("c"); got.Status != storage.StatusWaitingForApproval {
		t.Fatalf("status after the permission request = %s, want %s", got.Status, storage.StatusWaitingForApproval)
	}

	stop(t, m, "c", map[string]any{"last_assistant_message": "Approve the pending Git command."})
	if got, _ := m.Get("c"); got.Status != storage.StatusWaitingForInput {
		t.Fatalf("status after Stop = %s, want %s", got.Status, storage.StatusWaitingForInput)
	}
	if evs := waitingEvents(t, bus, "c"); len(evs) != 1 {
		t.Fatalf("got %d waiting-for-input events, want 1", len(evs))
	}
	ns, _ := inbox.List(context.Background(), notification.Filter{TaskID: "c", Type: event.AgentWaitingInput})
	if len(ns) != 1 || ns[0].Detail != "Approve the pending Git command." {
		t.Fatalf("want one waiting-for-input notification with the reply, got %+v", ns)
	}

	// The open approval is still answerable, and the answer still reaches the agent.
	if s := approvalStatus(t, m, aid); s != storage.ApprovalPending {
		t.Fatalf("approval status after Stop = %s, want %s", s, storage.ApprovalPending)
	}
	if _, err := m.approvals.Decide(context.Background(), approval.Response{ID: aid, TaskID: "c", Approve: true}); err != nil {
		t.Fatal(err)
	}
	if r := result(t, out); r.err != nil || r.d.Decision != "allow" {
		t.Fatalf("decision = %+v, %v", r.d, r.err)
	}
}

func TestStopWhenNotWorkingChangesNothing(t *testing.T) {
	m, bus, _ := newHookManager(t)
	addHookTask(t, m, "d", storage.StatusCompleted)
	stop(t, m, "d", map[string]any{"last_assistant_message": "hello"})
	if got, _ := m.Get("d"); got.Status != storage.StatusCompleted {
		t.Fatalf("status = %s, want %s", got.Status, storage.StatusCompleted)
	}
	if evs := waitingEvents(t, bus, "d"); len(evs) != 0 {
		t.Fatalf("got %d waiting-for-input events, want 0", len(evs))
	}
}
