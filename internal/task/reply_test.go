package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/notification"
	"personal-ai-workspace/internal/session"
	"personal-ai-workspace/internal/storage"
)

// withTestTmux gives the manager an isolated tmux server with one session per task id,
// each running `cat` so typed text shows up on the screen.
func withTestTmux(t *testing.T, m *Manager, ids ...string) {
	t.Helper()
	tm := &session.Tmux{Path: "tmux", Socket: fmt.Sprintf("pa-reply-test-%d", os.Getpid()), Width: 200, Height: 40, HistoryLimit: 1000}
	if ok, _ := tm.Available(); !ok {
		t.Skip("tmux not installed")
	}
	m.tmux = tm
	for _, id := range ids {
		name := "reply-" + id
		if err := tm.Start(name, t.TempDir(), []string{"cat"}); err != nil {
			t.Fatalf("start tmux session: %v", err)
		}
		t.Cleanup(func() { _ = tm.Kill(name) })
		now := time.Now().UTC()
		m.db.Create(&storage.AgentSession{ID: "s-" + id, TaskID: id, Provider: "claude", TmuxSession: name,
			State: storage.SessionActive, CreatedAt: now, UpdatedAt: now})
	}
}

func screenOf(t *testing.T, m *Manager, id string) string {
	t.Helper()
	out, err := m.tmux.Capture("reply-"+id, 50, false)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReplyTypesOneLineAndMarksQuestionRead(t *testing.T) {
	m, bus, inbox := newHookManager(t)
	addHookTask(t, m, "w", storage.StatusWaitingForInput)
	withTestTmux(t, m, "w")
	bus.Publish(context.Background(), event.Draft{Type: event.AgentWaitingInput, TaskID: "w", SessionID: "s-w", Message: "waiting"})
	bus.Publish(context.Background(), event.Draft{Type: event.AgentCompleted, TaskID: "w", Message: "other entry stays unread"})

	if _, err := m.Reply("w", "  yes,\r\ngo\tahead\x1b ", "tester"); err != nil {
		t.Fatal(err)
	}
	// `cat` echoes a line only once Enter arrives, so the line twice on screen means
	// the text was typed and submitted as one line.
	deadline := time.Now().Add(3 * time.Second)
	for strings.Count(screenOf(t, m, "w"), "yes, go ahead") < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("reply not typed as one submitted line; screen:\n%s", screenOf(t, m, "w"))
		}
		time.Sleep(50 * time.Millisecond)
	}
	ns, _ := inbox.List(context.Background(), notification.Filter{TaskID: "w", UnreadOnly: true})
	if len(ns) != 1 || ns[0].Type != event.AgentCompleted {
		t.Fatalf("want only the non-question entry unread, got %+v", ns)
	}
	var audits int64
	m.db.Model(&storage.AuditLog{}).Where("action = ? AND detail = ?", "task.reply", "chars=13").Count(&audits)
	if audits != 1 {
		t.Fatalf("want one task.reply audit with the length only, got %d", audits)
	}
}

func TestReplyRefusedWhenNotWaiting(t *testing.T) {
	m, _, _ := newHookManager(t)
	addHookTask(t, m, "r", storage.StatusRunning)
	got, err := m.Reply("r", "continue", "tester")
	if !errors.Is(err, ErrNotWaiting) || !errors.Is(err, ErrInvalidState) {
		t.Fatalf("err = %v, want ErrNotWaiting", err)
	}
	if got.Status != storage.StatusRunning {
		t.Fatalf("returned status %s, want RUNNING", got.Status)
	}
}

func TestReplyLengthBounds(t *testing.T) {
	m, _, _ := newHookManager(t)
	addHookTask(t, m, "l", storage.StatusWaitingForInput)
	for _, text := range []string{"", " \n\t ", strings.Repeat("é", replyMax+1)} {
		if _, err := m.Reply("l", text, "tester"); err == nil || errors.Is(err, ErrNotWaiting) {
			t.Errorf("reply of %d characters: err = %v, want a length error", len([]rune(text)), err)
		}
	}
}
