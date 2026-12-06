package notification

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/storage/sqlite"
)

// inboxActionIDs stores one event through the Inbox hook and returns the action ids
// recorded on the resulting notification.
func inboxActionIDs(t *testing.T, typ, taskID string) []string {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	in := NewInbox(db)
	ev := storage.Event{Seq: 1, ID: "ev-" + typ, Type: typ, Source: "test", Severity: "info",
		TaskID: taskID, Message: "m", Payload: "{}", CreatedAt: time.Now().UTC()}
	if err := in.Hook(db, ev); err != nil {
		t.Fatal(err)
	}
	var rec storage.Notification
	if err := db.Where("event_id = ?", ev.ID).First(&rec).Error; err != nil {
		t.Fatal(err)
	}
	var acts []Action
	if err := json.Unmarshal([]byte(rec.Actions), &acts); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(acts))
	for _, a := range acts {
		ids = append(ids, a.ID)
	}
	return ids
}

// TestInboxReadByTask checks that start entries never count as unread and that
// opening a task (MarkAllRead with its id) leaves other tasks' entries unread.
func TestInboxReadByTask(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	in := NewInbox(db)
	seq := int64(0)
	add := func(typ, task string) {
		seq++
		ev := storage.Event{Seq: seq, ID: fmt.Sprintf("ev-%d", seq), Type: typ, Source: "test", Severity: "info",
			TaskID: task, Message: "m", Payload: "{}", CreatedAt: time.Now().UTC()}
		if err := in.Hook(db, ev); err != nil {
			t.Fatal(err)
		}
	}
	add(event.AgentStarted, "a")
	add(event.AgentStarted, "b")
	if n := in.UnreadCount(); n != 0 {
		t.Fatalf("start entries count as unread: %d", n)
	}
	add(event.AgentWaitingInput, "a")
	add(event.AgentPermission, "a")
	add(event.AgentWaitingInput, "b")
	if n := in.MarkAllRead("a"); n != 2 {
		t.Errorf("MarkAllRead(a) marked %d, want 2", n)
	}
	if n := in.UnreadCount(); n != 1 {
		t.Errorf("after opening task a: unread %d, want 1 (task b)", n)
	}
	if n := in.MarkAllRead(""); n != 1 || in.UnreadCount() != 0 {
		t.Errorf("MarkAllRead(\"\") marked %d, unread %d; want 1 and 0", n, in.UnreadCount())
	}
}

// TestInboxMarkDoneAction checks that only a task's waiting-for-input item offers
// "Mark done", so the user can close a finished task from the message they just read.
func TestInboxMarkDoneAction(t *testing.T) {
	got := inboxActionIDs(t, event.AgentWaitingInput, "task-1")
	if want := []string{"open_terminal", "open_task", "complete"}; !slices.Equal(got, want) {
		t.Errorf("waiting for input: actions %v, want %v", got, want)
	}
	if got := inboxActionIDs(t, event.AgentWaitingInput, ""); slices.Contains(got, "complete") {
		t.Errorf("waiting for input without a task offers complete: %v", got)
	}
	for _, typ := range []string{event.AgentStarted, event.AgentCompleted, event.AgentFailed, event.AgentPermission} {
		if got := inboxActionIDs(t, typ, "task-1"); slices.Contains(got, "complete") {
			t.Errorf("%s offers complete: %v", typ, got)
		}
	}
}

// TestLastReplies checks that each task gets its newest stored reply, that worktree
// warnings (same detail column) and empty replies never count, and that long replies are
// cut by runes.
func TestLastReplies(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	in := NewInbox(db)
	seq := int64(0)
	add := func(typ, task, payload string) {
		seq++
		ev := storage.Event{Seq: seq, ID: fmt.Sprintf("ev-%d", seq), Type: typ, Source: "test", Severity: "info",
			TaskID: task, Message: "m", Payload: payload, CreatedAt: time.Now().UTC()}
		if err := in.Hook(db, ev); err != nil {
			t.Fatal(err)
		}
	}
	long := strings.Repeat("é", 300)
	add(event.AgentWaitingInput, "a", `{"last_message":"first"}`)
	add(event.AgentWaitingInput, "b", `{"last_message":"`+long+`"}`)
	add(event.AgentWaitingInput, "a", `{"last_message":"newest"}`)
	add(event.AgentWaitingInput, "a", `{}`) // newer but empty: the stored reply stays
	add(event.WorktreeWarning, "c", `{"detail":"worktree kept"}`)
	add(event.AgentWaitingInput, "d", `{"last_message":"not listed"}`)

	got, err := in.LastReplies([]string{"a", "b", "c"}, 280)
	if err != nil {
		t.Fatal(err)
	}
	if got["a"] != "newest" {
		t.Errorf("a = %q, want newest", got["a"])
	}
	if want := strings.Repeat("é", 280) + "…"; got["b"] != want {
		t.Errorf("b has %d runes, want 280 + …", len([]rune(got["b"])))
	}
	if _, ok := got["c"]; ok {
		t.Errorf("worktree warning returned as a reply: %q", got["c"])
	}
	if _, ok := got["d"]; ok || len(got) != 2 {
		t.Errorf("unexpected entries: %v", got)
	}
	if empty, err := in.LastReplies(nil, 280); err != nil || len(empty) != 0 {
		t.Errorf("empty id list = %v, %v; want empty map", empty, err)
	}
}
