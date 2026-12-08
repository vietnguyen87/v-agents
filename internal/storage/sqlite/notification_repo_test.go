package sqlite

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/notification"
	"personal-ai-workspace/internal/storage"
)

var _ notification.Repository = (*NotificationRepo)(nil)

// project stores Inbox entries for events with increasing seq, as the bus would.
func project(t *testing.T, in *notification.Inbox) func(typ, task, payload string) {
	seq := int64(0)
	return func(typ, task, payload string) {
		t.Helper()
		seq++
		ev := domain.Event{Seq: seq, ID: fmt.Sprintf("ev-%d", seq), Type: typ, Source: "test", Severity: "info",
			TaskID: task, Message: "m", Payload: payload, CreatedAt: time.Now().UTC()}
		if err := in.Project(context.Background(), ev); err != nil {
			t.Fatal(err)
		}
	}
}

// Start entries never count as unread, and opening a task (MarkAllRead with its id)
// leaves other tasks' entries unread.
func TestInboxReadByTask(t *testing.T) {
	_, _, in := newBusAndInbox(t)
	ctx := context.Background()
	add := project(t, in)
	add(event.AgentStarted, "a", "{}")
	add(event.AgentStarted, "b", "{}")
	if n := in.UnreadCount(ctx); n != 0 {
		t.Fatalf("start entries count as unread: %d", n)
	}
	add(event.AgentWaitingInput, "a", "{}")
	add(event.AgentPermission, "a", "{}")
	add(event.AgentWaitingInput, "b", "{}")
	if n := in.MarkAllRead(ctx, "a"); n != 2 {
		t.Errorf("MarkAllRead(a) marked %d, want 2", n)
	}
	if n := in.UnreadCount(ctx); n != 1 {
		t.Errorf("after opening task a: unread %d, want 1 (task b)", n)
	}
	if n := in.MarkAllRead(ctx, ""); n != 1 || in.UnreadCount(ctx) != 0 {
		t.Errorf("MarkAllRead(\"\") marked %d, unread %d; want 1 and 0", n, in.UnreadCount(ctx))
	}
}

// Answering a question marks only the task's waiting-for-input entries read.
func TestInboxMarkWaitingInputRead(t *testing.T) {
	_, _, in := newBusAndInbox(t)
	ctx := context.Background()
	add := project(t, in)
	add(event.AgentWaitingInput, "a", "{}")
	add(event.AgentWaitingInput, "a", "{}")
	add(event.AgentCompleted, "a", "{}")
	add(event.AgentWaitingInput, "b", "{}")
	if err := in.MarkWaitingInputRead(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	unread, _ := in.List(ctx, notification.Filter{UnreadOnly: true})
	if len(unread) != 2 {
		t.Fatalf("unread %d, want 2 (a's completed entry and b's question)", len(unread))
	}
	for _, n := range unread {
		if n.TaskID == "a" && n.Type == event.AgentWaitingInput {
			t.Fatalf("a's question still unread: %+v", n)
		}
	}
}

// Each task gets its newest stored reply; worktree warnings (same detail column) and
// empty replies never count; long replies are cut by runes.
func TestLastReplies(t *testing.T) {
	_, _, in := newBusAndInbox(t)
	ctx := context.Background()
	add := project(t, in)
	long := strings.Repeat("é", 300)
	add(event.AgentWaitingInput, "a", `{"last_message":"first"}`)
	add(event.AgentWaitingInput, "b", `{"last_message":"`+long+`"}`)
	add(event.AgentWaitingInput, "a", `{"last_message":"newest"}`)
	add(event.AgentWaitingInput, "a", `{}`) // newer but empty: the stored reply stays
	add(event.WorktreeWarning, "c", `{"detail":"worktree kept"}`)
	add(event.AgentWaitingInput, "d", `{"last_message":"not listed"}`)

	got, err := in.LastReplies(ctx, []string{"a", "b", "c"}, 280)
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
	if empty, err := in.LastReplies(ctx, nil, 280); err != nil || len(empty) != 0 {
		t.Errorf("empty id list = %v, %v; want empty map", empty, err)
	}
}

func TestLatestSeqs(t *testing.T) {
	_, _, in := newBusAndInbox(t)
	ctx := context.Background()
	add := project(t, in)
	add(event.AgentWaitingInput, "a", "{}") // 1
	add(event.AgentPermission, "a", "{}")   // 2
	add(event.AgentWaitingInput, "a", "{}") // 3
	add(event.AgentApproval, "a", "{}")     // 4
	add(event.AgentCompleted, "a", "{}")    // 5: not a prompt
	add(event.AgentPermission, "b", "{}")   // 6
	add(event.AgentWaitingInput, "x", "{}") // 7: not listed
	got, err := in.LatestSeqs(ctx, []string{"a", "b"})
	if err != nil {
		t.Fatal(err)
	}
	if got["a"] != (notification.Latest{Reply: 3, Permission: 4}) || got["b"] != (notification.Latest{Permission: 6}) || len(got) != 2 {
		t.Fatalf("latest = %+v", got)
	}
}

func TestInboxMarkReadAndListFilters(t *testing.T) {
	_, _, in := newBusAndInbox(t)
	ctx := context.Background()
	add := project(t, in)
	add(event.AgentFailed, "a", "{}")
	add(event.AgentCompleted, "b", "{}")
	all, _ := in.List(ctx, notification.Filter{})
	if len(all) != 2 || all[0].EventSeq != 2 {
		t.Fatalf("list not newest first: %+v", all)
	}
	n, err := in.MarkRead(ctx, all[1].ID)
	if err != nil || n.ReadAt == nil {
		t.Fatalf("mark read: %+v, %v", n, err)
	}
	again, _ := in.MarkRead(ctx, all[1].ID)
	if !again.ReadAt.Equal(*n.ReadAt) {
		t.Error("marking a read entry again changed read_at")
	}
	if _, err := in.MarkRead(ctx, "missing"); err != notification.ErrNotFound {
		t.Errorf("missing id: err %v, want ErrNotFound", err)
	}
	if unread, _ := in.List(ctx, notification.Filter{UnreadOnly: true}); len(unread) != 1 || unread[0].TaskID != "b" {
		t.Errorf("unread = %+v", unread)
	}
	if since, _ := in.List(ctx, notification.Filter{SinceSeq: 1, Type: event.AgentCompleted, TaskID: "b"}); len(since) != 1 {
		t.Errorf("filtered = %+v", since)
	}
}

// Prune keeps unread entries whatever their age.
func TestInboxPruneKeepsUnread(t *testing.T) {
	db, _, in := newBusAndInbox(t)
	ctx := context.Background()
	old := time.Now().UTC().Add(-48 * time.Hour)
	readAt := old
	for i, n := range []storage.Notification{
		{ID: "old-read", EventSeq: 1, CreatedAt: old, ReadAt: &readAt},
		{ID: "old-unread", EventSeq: 2, CreatedAt: old},
		{ID: "new-read", EventSeq: 3, CreatedAt: time.Now().UTC(), ReadAt: &readAt},
	} {
		if err := db.Create(&n).Error; err != nil {
			t.Fatal(i, err)
		}
	}
	if err := in.Prune(ctx, 24*time.Hour); err != nil {
		t.Fatal(err)
	}
	var ids []string
	db.Model(&storage.Notification{}).Order("id").Pluck("id", &ids)
	if strings.Join(ids, ",") != "new-read,old-unread" {
		t.Fatalf("kept %v", ids)
	}
}
