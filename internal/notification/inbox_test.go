package notification

import (
	"encoding/json"
	"path/filepath"
	"slices"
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
