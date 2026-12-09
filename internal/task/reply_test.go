package task

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"personal-ai-workspace/internal/domain"
)

// withSessions gives each task id a live terminal session named "reply-<id>".
func withSessions(t *testing.T, m *Manager, ids ...string) {
	t.Helper()
	for _, id := range ids {
		name := "reply-" + id
		if err := runnerOf(m).Start(name, t.TempDir(), []string{"cat"}); err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		worldOf(m).putSession(domain.AgentSession{ID: "s-" + id, TaskID: id, Provider: "claude", TmuxSession: name,
			State: domain.SessionActive, CreatedAt: now, UpdatedAt: now})
	}
}

func TestReplyTypesOneLineAndMarksQuestionRead(t *testing.T) {
	m, _, inbox := newHookManager(t)
	addHookTask(t, m, "w", domain.StatusWaitingForInput)
	withSessions(t, m, "w")

	if _, err := m.Reply(context.Background(), "w", "  yes,\r\ngo\tahead\x1b ", "tester"); err != nil {
		t.Fatal(err)
	}
	// One line of plain text, then Enter: control characters became spaces.
	p, _ := runnerOf(m).pane("reply-w")
	if !slices.Equal(p.input, []string{"text:yes, go ahead", "key:Enter"}) {
		t.Fatalf("typed %q", p.input)
	}
	if !slices.Equal(inbox.marked, []string{"w"}) {
		t.Fatalf("waiting-for-input entries marked read for %v, want [w]", inbox.marked)
	}
	if a := worldOf(m).auditsOf("task.reply"); len(a) != 1 || a[0].Detail != "chars=13" {
		t.Fatalf("want one task.reply audit with the length only, got %+v", a)
	}
}

func TestReplyRefusedWhenNotWaiting(t *testing.T) {
	m, _, _ := newHookManager(t)
	addHookTask(t, m, "r", domain.StatusRunning)
	got, err := m.Reply(context.Background(), "r", "continue", "tester")
	if !errors.Is(err, ErrNotWaiting) || !errors.Is(err, ErrInvalidState) {
		t.Fatalf("err = %v, want ErrNotWaiting", err)
	}
	if got.Status != domain.StatusRunning {
		t.Fatalf("returned status %s, want RUNNING", got.Status)
	}
}

func TestReplyLengthBounds(t *testing.T) {
	m, _, _ := newHookManager(t)
	addHookTask(t, m, "l", domain.StatusWaitingForInput)
	for _, text := range []string{"", " \n\t ", strings.Repeat("é", replyMax+1)} {
		if _, err := m.Reply(context.Background(), "l", text, "tester"); err == nil || errors.Is(err, ErrNotWaiting) {
			t.Errorf("reply of %d characters: err = %v, want a length error", len([]rune(text)), err)
		}
	}
}
