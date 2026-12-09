package task

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"personal-ai-workspace/internal/agent/hookclient"
	"personal-ai-workspace/internal/approval"
	"personal-ai-workspace/internal/storage"
)

type hookResult struct {
	d   hookclient.Decision
	err error
}

// permission runs a PermissionRequest hook in the background, the way the agent's hook
// process waits on it, and returns the id of the approval it created.
func permission(t *testing.T, ctx context.Context, m *Manager, id string, payload map[string]any) (string, <-chan hookResult) {
	t.Helper()
	body, _ := json.Marshal(payload)
	out := make(chan hookResult, 1)
	go func() {
		d, err := m.HandleHook(ctx, "claude", "PermissionRequest", id, testHookToken, body)
		out <- hookResult{d, err}
	}()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if list, _ := m.approvals.List(context.Background(), string(storage.ApprovalPending), id, 5); len(list) == 1 {
			return list[0].ID, out
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("approval not created")
	return "", nil
}

func result(t *testing.T, ch <-chan hookResult) hookResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(2 * time.Second):
		t.Fatal("hook did not return")
	}
	return hookResult{}
}

func askPayload() map[string]any {
	return map[string]any{"tool_name": "AskUserQuestion", "tool_input": map[string]any{"questions": []any{
		map[string]any{"question": "Which database?", "header": "DB", "multiSelect": false,
			"options": []any{map[string]any{"label": "SQLite"}, map[string]any{"label": "Postgres"}}},
	}}}
}

func approvalStatus(t *testing.T, m *Manager, id string) storage.ApprovalStatus {
	t.Helper()
	var r storage.ApprovalRequest
	m.db.First(&r, "id = ?", id)
	return r.Status
}

func TestQuestionAnswerReturnsUpdatedInput(t *testing.T) {
	m, _, _ := newHookManager(t)
	addHookTask(t, m, "q", storage.StatusRunning)
	aid, out := permission(t, context.Background(), m, "q", askPayload())
	if _, err := m.approvals.Answer(context.Background(), aid, "q", map[string]string{"Which database?": "Postgres"}); err != nil {
		t.Fatal(err)
	}
	r := result(t, out)
	if r.err != nil || r.d.Decision != "allow" {
		t.Fatalf("decision = %+v, %v", r.d, r.err)
	}
	// The questions are echoed from the live payload, next to the answers.
	raw, _ := json.Marshal(r.d.UpdatedInput)
	want := `{"answers":{"Which database?":"Postgres"},"questions":[{"header":"DB","multiSelect":false,"options":[{"label":"SQLite"},{"label":"Postgres"}],"question":"Which database?"}]}`
	if string(raw) != want {
		t.Fatalf("updatedInput = %s", raw)
	}
	if got, _ := m.Get("q"); got.Status != storage.StatusRunning {
		t.Fatalf("task status = %s", got.Status)
	}
}

func TestPostToolUseClosesApprovalAnsweredInTerminal(t *testing.T) {
	m, _, _ := newHookManager(t)
	addHookTask(t, m, "b", storage.StatusRunning)
	call := map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "touch x", "description": "d"}}
	aid, out := permission(t, context.Background(), m, "b", call)

	// The user pressed Yes in Claude's own prompt: the tool ran and PostToolUse arrives.
	body, _ := json.Marshal(call)
	if _, err := m.HandleHook(context.Background(), "claude", "PostToolUse", "b", testHookToken, body); err != nil {
		t.Fatal(err)
	}
	r := result(t, out)
	if r.err != nil || r.d.Decision != "" {
		t.Fatalf("hook must give no answer of its own, got %+v, %v", r.d, r.err)
	}
	if s := approvalStatus(t, m, aid); s != storage.ApprovalAnswered {
		t.Fatalf("approval status = %s", s)
	}
	if _, err := m.approvals.Decide(context.Background(), approval.Response{ID: aid, TaskID: "b", Approve: true}); err == nil {
		t.Fatal("a phone approve after the terminal answer must be refused")
	}
}

func TestPostToolUseClosesQuestionAnsweredInTerminal(t *testing.T) {
	m, _, _ := newHookManager(t)
	addHookTask(t, m, "q2", storage.StatusRunning)
	aid, out := permission(t, context.Background(), m, "q2", askPayload())
	post := askPayload()
	post["tool_input"].(map[string]any)["answers"] = map[string]any{"Which database?": "SQLite"}
	body, _ := json.Marshal(post)
	if _, err := m.HandleHook(context.Background(), "claude", "PostToolUse", "q2", testHookToken, body); err != nil {
		t.Fatal(err)
	}
	if r := result(t, out); r.d.Decision != "" {
		t.Fatalf("decision = %+v", r.d)
	}
	if s := approvalStatus(t, m, aid); s != storage.ApprovalAnswered {
		t.Fatalf("approval status = %s", s)
	}
}

func TestHookGoneClosesApproval(t *testing.T) {
	m, _, _ := newHookManager(t)
	addHookTask(t, m, "n", storage.StatusRunning)
	ctx, cancel := context.WithCancel(context.Background())
	aid, out := permission(t, ctx, m, "n", map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "rm -rf build"}})
	cancel() // Claude killed the hook: the user answered No or interrupted in the terminal.
	r := result(t, out)
	if !errors.Is(r.err, context.Canceled) || r.d.Decision != "" {
		t.Fatalf("result = %+v, %v", r.d, r.err)
	}
	if s := approvalStatus(t, m, aid); s != storage.ApprovalAnswered {
		t.Fatalf("approval status = %s", s)
	}
	// The interactive agent is back at its prompt: waiting for input, not for an approval.
	if got, _ := m.Get("n"); got.Status != storage.StatusWaitingForInput {
		t.Fatalf("task status = %s, want WAITING_FOR_INPUT", got.Status)
	}
}
