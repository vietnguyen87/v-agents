package task

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/security"
)

const testHookToken = "hook_test_token"

// newHookManager builds a manager on fakes, enough to drive HandleHook.
func newHookManager(t *testing.T) (*Manager, *event.Bus, *recInbox) {
	t.Helper()
	m := newTestManager(t)
	return m, busOf(m), inboxOf(m)
}

func addHookTask(t *testing.T, m *Manager, id string, status domain.TaskStatus) {
	t.Helper()
	now := time.Now().UTC()
	worldOf(m).putTask(domain.Task{ID: id, Title: "T " + id, Provider: "claude", Category: "coding", Mode: agent.ModeInteractive,
		Status: status, SessionID: "s-" + id, HookTokenHash: security.HashSecret(testHookToken),
		CreatedAt: now, UpdatedAt: now, LastActivityAt: now})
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
	m, bus, _ := newHookManager(t)
	addHookTask(t, m, "a", domain.StatusRunning)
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
	m, bus, _ := newHookManager(t)
	addHookTask(t, m, "b", domain.StatusRunning)
	stop(t, m, "b", map[string]any{"last_assistant_message": "   "})

	evs := waitingEvents(t, bus, "b")
	if len(evs) != 1 {
		t.Fatalf("got %d waiting-for-input events, want 1", len(evs))
	}
	if strings.Contains(evs[0].Payload, "last_message") {
		t.Fatalf("payload has last_message for an empty reply: %s", evs[0].Payload)
	}
}

// Codex can end its turn while its approval request is still open. The task must then wait
// for input, or it shows "needs approval" with nothing to answer once the approval expires.
func TestStopWhileWaitingForApprovalWaitsForInput(t *testing.T) {
	m, bus, _ := newHookManager(t)
	addHookTask(t, m, "c", domain.StatusRunning)
	aid, out := permission(t, context.Background(), m, "c",
		map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "git commit -m demo"}})
	if got, _ := m.Get(context.Background(), "c"); got.Status != domain.StatusWaitingForApproval {
		t.Fatalf("status after the permission request = %s, want %s", got.Status, domain.StatusWaitingForApproval)
	}

	stop(t, m, "c", map[string]any{"last_assistant_message": "Approve the pending Git command."})
	if got, _ := m.Get(context.Background(), "c"); got.Status != domain.StatusWaitingForInput {
		t.Fatalf("status after Stop = %s, want %s", got.Status, domain.StatusWaitingForInput)
	}
	if evs := waitingEvents(t, bus, "c"); len(evs) != 1 || !strings.Contains(evs[0].Payload, `"last_message":"Approve the pending Git command."`) {
		t.Fatalf("want one waiting-for-input event with the reply, got %+v", evs)
	}

	// The open approval is still answerable, and the answer still reaches the agent.
	if s := approvalStatus(t, m, aid); s != domain.ApprovalPending {
		t.Fatalf("approval status after Stop = %s, want %s", s, domain.ApprovalPending)
	}
	if _, err := approvalsOf(m).Decide(context.Background(), approval.Response{ID: aid, TaskID: "c", Approve: true}); err != nil {
		t.Fatal(err)
	}
	if r := result(t, out); r.err != nil || r.d.Decision != "allow" {
		t.Fatalf("decision = %+v, %v", r.d, r.err)
	}
}

func TestStopWhenNotWorkingChangesNothing(t *testing.T) {
	m, bus, _ := newHookManager(t)
	addHookTask(t, m, "d", domain.StatusCompleted)
	stop(t, m, "d", map[string]any{"last_assistant_message": "hello"})
	if got, _ := m.Get(context.Background(), "d"); got.Status != domain.StatusCompleted {
		t.Fatalf("status = %s, want %s", got.Status, domain.StatusCompleted)
	}
	if evs := waitingEvents(t, bus, "d"); len(evs) != 0 {
		t.Fatalf("got %d waiting-for-input events, want 0", len(evs))
	}
}

// payloadOf decodes an event's JSON payload.
func payloadOf(t *testing.T, e domain.Event) map[string]any {
	t.Helper()
	var p map[string]any
	if err := json.Unmarshal([]byte(e.Payload), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStopFailureIsRecordedWithoutChangingTheTask(t *testing.T) {
	m, bus, _ := newHookManager(t)
	addHookTask(t, m, "a", domain.StatusRunning)
	secret := "sk-" + strings.Repeat("A", 40)
	// Shape of a real Claude Code 2.1.334 payload for a 429.
	body, _ := json.Marshal(map[string]any{"hook_event_name": "StopFailure", "error": "rate_limit",
		"last_assistant_message": "API Error: limit reached " + secret, "transcript_path": "/Users/me/.claude/x.jsonl",
		"cwd": "/Users/me/repo", "scratchpad_dir": "/Users/me/tmp", "effort": map[string]any{"level": "high"}})
	if _, err := m.HandleHook(context.Background(), "claude", "StopFailure", "a", testHookToken, body); err != nil {
		t.Fatal(err)
	}

	if got := worldOf(m).task("a").Status; got != domain.StatusRunning {
		t.Fatalf("status = %s, want RUNNING: the record must not move the task", got)
	}
	all, _ := bus.List(context.Background(), event.Query{})
	var rec []domain.Event
	for _, e := range all {
		switch e.Type {
		case event.AgentStopFailure:
			rec = append(rec, e)
		case event.AgentWaitingInput, event.AgentStalled, event.AgentFailed:
			t.Fatalf("unexpected %s event: StopFailure is recorded only", e.Type)
		}
	}
	if len(rec) != 1 {
		t.Fatalf("got %d stop-failure events, want 1", len(rec))
	}
	var p struct {
		Keys []string `json:"keys"`
		Raw  string   `json:"raw"`
	}
	json.Unmarshal([]byte(rec[0].Payload), &p)
	if strings.Join(p.Keys, ",") != "cwd,effort,error,hook_event_name,last_assistant_message,scratchpad_dir,transcript_path" {
		t.Fatalf("keys = %v", p.Keys)
	}
	if !strings.Contains(p.Raw, `"error":"rate_limit"`) || strings.Contains(p.Raw, "sk-") || strings.Contains(p.Raw, "/Users/me") {
		t.Fatalf("raw must keep the error, mask secrets and drop paths: %s", p.Raw)
	}
}
