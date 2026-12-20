package notification

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

// memRepo is an in-memory Repository for the Inbox rules. The SQL-backed behaviour
// (filters, latest per task, scoped marking) is tested on the sqlite repository.
type memRepo struct {
	rows    []domain.Notification
	details map[string]string
	marked  []ReadScope
	err     error
}

func (r *memRepo) Insert(_ context.Context, n domain.Notification) error {
	r.rows = append(r.rows, n)
	return r.err
}

func (r *memRepo) Get(_ context.Context, id string) (domain.Notification, error) {
	for _, n := range r.rows {
		if n.ID == id {
			return n, nil
		}
	}
	return domain.Notification{}, errors.New("record not found")
}

func (r *memRepo) List(_ context.Context, f Filter) ([]domain.Notification, error) {
	return r.rows[:min(len(r.rows), f.Limit)], nil
}

func (r *memRepo) LatestDetails(context.Context, []string, string) (map[string]string, error) {
	return r.details, r.err
}

func (r *memRepo) MaxSeqs(context.Context, []string, []string) ([]TypeSeq, error) { return nil, nil }

func (r *memRepo) CountUnread(context.Context) (int64, error) { return 0, r.err }

func (r *memRepo) MarkRead(_ context.Context, s ReadScope, _ time.Time) (int64, error) {
	r.marked = append(r.marked, s)
	return 1, r.err
}

func (r *memRepo) DeleteReadBefore(context.Context, time.Time) error { return nil }

var t0 = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

func newMemInbox() (*Inbox, *memRepo) {
	repo := &memRepo{}
	return NewInbox(repo, func() time.Time { return t0 }, slog.New(slog.NewTextHandler(io.Discard, nil))), repo
}

// projected stores one event through the Inbox projector and returns the entry.
func projected(t *testing.T, typ, taskID, payload string) (domain.Notification, bool) {
	t.Helper()
	in, repo := newMemInbox()
	ev := domain.Event{Seq: 1, ID: "ev-" + typ, Type: typ, Source: "test", Severity: "info",
		TaskID: taskID, Message: "m", Payload: payload, CreatedAt: t0}
	if err := in.Project(context.Background(), ev); err != nil {
		t.Fatal(err)
	}
	if len(repo.rows) == 0 {
		return domain.Notification{}, false
	}
	return repo.rows[0], true
}

func actionIDs(t *testing.T, n domain.Notification) []string {
	t.Helper()
	var acts []Action
	if err := json.Unmarshal([]byte(n.Actions), &acts); err != nil {
		t.Fatal(err)
	}
	ids := make([]string, 0, len(acts))
	for _, a := range acts {
		ids = append(ids, a.ID)
	}
	return ids
}

// Only a task's waiting-for-input item offers "Mark done", so the user can close a
// finished task from the message they just read.
func TestInboxMarkDoneAction(t *testing.T) {
	n, _ := projected(t, event.AgentWaitingInput, "task-1", "{}")
	if got, want := actionIDs(t, n), []string{"open_terminal", "open_task", "complete"}; !slices.Equal(got, want) {
		t.Errorf("waiting for input: actions %v, want %v", got, want)
	}
	n, _ = projected(t, event.AgentWaitingInput, "", "{}")
	if got := actionIDs(t, n); slices.Contains(got, "complete") {
		t.Errorf("waiting for input without a task offers complete: %v", got)
	}
	for _, typ := range []string{event.AgentStarted, event.AgentCompleted, event.AgentFailed, event.AgentPermission} {
		n, _ := projected(t, typ, "task-1", "{}")
		if got := actionIDs(t, n); slices.Contains(got, "complete") {
			t.Errorf("%s offers complete: %v", typ, got)
		}
	}
}

// Approve/reject need a structured approval; without one the user answers in the terminal.
func TestInboxApprovalActionsNeedApprovalID(t *testing.T) {
	n, _ := projected(t, event.AgentPermission, "task-1", "{}")
	if got := actionIDs(t, n); slices.Contains(got, "approve") || slices.Contains(got, "reject") {
		t.Errorf("startup prompt offers approve/reject: %v", got)
	}
	n, _ = projected(t, event.AgentApproval, "task-1", `{"approval_id":"ap-1"}`)
	if got := actionIDs(t, n); !slices.Equal(got, []string{"approve", "reject", "open_terminal"}) || n.ApprovalID != "ap-1" {
		t.Errorf("structured approval: actions %v, approval %q", got, n.ApprovalID)
	}
}

func TestInboxProjection(t *testing.T) {
	if _, ok := projected(t, event.HostThreshold, "", "{}"); ok {
		t.Error("host threshold events reached the Inbox")
	}
	if _, ok := projected(t, event.TaskStatusChanged, "t", "{}"); ok {
		t.Error("status changes reached the Inbox")
	}
	n, _ := projected(t, event.AgentStarted, "t", "{}")
	if n.ReadAt == nil || !n.ReadAt.Equal(t0) {
		t.Errorf("start entry read_at = %v, want the event time", n.ReadAt)
	}
	n, _ = projected(t, event.AgentWaitingInput, "t", `{"last_message":"done?"}`)
	if n.Detail != "done?" || n.ReadAt != nil || n.EventSeq != 1 || n.EventID == "" || n.ID == "" {
		t.Errorf("waiting entry = %+v", n)
	}
	n, _ = projected(t, event.WorktreeWarning, "t", `{"detail":"kept","last_message":"ignored"}`)
	if n.Detail != "kept" {
		t.Errorf("worktree warning detail = %q, want the payload detail", n.Detail)
	}
}

func TestInboxProjectReturnsRepositoryError(t *testing.T) {
	in, repo := newMemInbox()
	repo.err = errors.New("disk full")
	if err := in.Project(context.Background(), domain.Event{Type: event.AgentFailed}); err == nil {
		t.Fatal("projector swallowed the write error: the event would commit without its Inbox entry")
	}
}

func TestInboxReadRules(t *testing.T) {
	in, repo := newMemInbox()
	ctx := context.Background()
	if _, err := in.MarkRead(ctx, "missing"); err != ErrNotFound {
		t.Fatalf("missing: %v", err)
	}
	read := t0.Add(-time.Hour)
	repo.rows = []domain.Notification{{ID: "unread"}, {ID: "read", ReadAt: &read}}
	n, err := in.MarkRead(ctx, "unread")
	if err != nil || n.ReadAt == nil || !n.ReadAt.Equal(t0) {
		t.Fatalf("mark unread: %+v, %v", n, err)
	}
	if n, _ := in.MarkRead(ctx, "read"); !n.ReadAt.Equal(read) {
		t.Errorf("already read entry changed: %v", n.ReadAt)
	}
	in.MarkWaitingInputRead(ctx, "t1")
	want := []ReadScope{{ID: "unread"}, {TaskID: "t1", Type: event.AgentWaitingInput}}
	if !slices.Equal(repo.marked, want) {
		t.Errorf("marked scopes %v, want %v", repo.marked, want)
	}
}

func TestInboxListClampsLimit(t *testing.T) {
	in, repo := newMemInbox()
	repo.rows = make([]domain.Notification, 600)
	for _, limit := range []int{0, 501} {
		if got, _ := in.List(context.Background(), Filter{Limit: limit}); len(got) != 100 {
			t.Errorf("limit %d returned %d, want the default 100", limit, len(got))
		}
	}
}

func TestLastRepliesCutsByRunes(t *testing.T) {
	in, repo := newMemInbox()
	repo.details = map[string]string{"a": "héllo wörld", "b": "ok"}
	got, err := in.LastReplies(context.Background(), []string{"a", "b"}, 5)
	if err != nil || got["a"] != "héllo…" || got["b"] != "ok" {
		t.Fatalf("got %v, %v", got, err)
	}
}

// A secret is masked before the reply is cut, so a cut cannot leave half of it readable.
func TestLastRepliesMasksBeforeCutting(t *testing.T) {
	in, repo := newMemInbox()
	repo.details = map[string]string{"a": "export DB_PASSWORD=hunter2hunter2 now"}
	got, err := in.LastReplies(context.Background(), []string{"a"}, 30)
	if err != nil || strings.Contains(got["a"], "hunter") || !strings.Contains(got["a"], "DB_PASSWORD=[REDACTED]") {
		t.Fatalf("got %q, %v", got["a"], err)
	}
}

// A quiet task's item offers the terminal only: there is nothing to approve or reply to.
func TestInboxStalledTaskAction(t *testing.T) {
	n, _ := projected(t, event.AgentStalled, "task-1", `{"quiet_minutes":5}`)
	if got := actionIDs(t, n); !slices.Equal(got, []string{"open_terminal"}) || n.ReadAt != nil || n.Detail != "" {
		t.Errorf("actions %v, read %v, detail %q", got, n.ReadAt, n.Detail)
	}
}
