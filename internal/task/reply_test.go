package task

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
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

// Two replies at once (two phones, or a double tap) type exactly once: the first moves the
// task to RUNNING before typing, so the second finds it no longer waiting.
func TestConcurrentRepliesTypeOnce(t *testing.T) {
	m, _, _ := newHookManager(t)
	addHookTask(t, m, "c", domain.StatusWaitingForInput)
	withSessions(t, m, "c")
	gate := make(chan struct{})
	runnerOf(m).sendGate = gate

	results := make(chan error, 2)
	for range 2 {
		go func() { _, err := m.Reply(context.Background(), "c", "go on", "tester"); results <- err }()
	}
	// The refused reply returns while the accepted one is still typing.
	var errs []error
	select {
	case err := <-results:
		errs = append(errs, err)
	case <-time.After(5 * time.Second):
		t.Fatal("no reply returned while the terminal was busy")
	}
	close(gate)
	errs = append(errs, <-results)
	refused := 0
	for _, err := range errs {
		if errors.Is(err, ErrNotWaiting) {
			refused++
		} else if err != nil {
			t.Fatalf("unexpected error %v", err)
		}
	}
	p, _ := runnerOf(m).pane("reply-c")
	if refused != 1 || !slices.Equal(p.input, []string{"text:go on", "key:Enter"}) {
		t.Fatalf("refused %d, typed %q; want one refusal and one reply", refused, p.input)
	}
	if got := worldOf(m).task("c"); got.Status != domain.StatusRunning {
		t.Fatalf("status %s, want RUNNING", got.Status)
	}
}

// A reply that cannot be typed leaves the task waiting, so it can be answered again.
func TestReplyNotDeliveredKeepsTaskWaiting(t *testing.T) {
	m, _, _ := newHookManager(t)
	addHookTask(t, m, "x", domain.StatusWaitingForInput) // no terminal session
	if _, err := m.Reply(context.Background(), "x", "hello", "tester"); err == nil || errors.Is(err, ErrNotWaiting) {
		t.Fatalf("err = %v, want a delivery error", err)
	}
	if got := worldOf(m).task("x"); got.Status != domain.StatusWaitingForInput {
		t.Fatalf("status %s, want WAITING_FOR_INPUT", got.Status)
	}
}

// After a reply the task can wait again without a new question (Esc in the terminal, a
// hook that left): a reply is accepted then, there is no lockout.
func TestReplyAcceptedWhenTaskWaitsAgain(t *testing.T) {
	m, _, _ := newHookManager(t)
	addHookTask(t, m, "e", domain.StatusWaitingForInput)
	withSessions(t, m, "e")
	if _, err := m.Reply(context.Background(), "e", "first", "tester"); err != nil {
		t.Fatal(err)
	}
	if !m.setStatusIf(context.Background(), "e", domain.StatusWaitingForInput, "interrupted", domain.StatusRunning) {
		t.Fatal("could not move the task back to waiting")
	}
	if _, err := m.Reply(context.Background(), "e", "second", "tester"); err != nil {
		t.Fatalf("second reply after waiting again: %v", err)
	}
	p, _ := runnerOf(m).pane("reply-e")
	if !slices.Equal(p.input, []string{"text:first", "key:Enter", "text:second", "key:Enter"}) {
		t.Fatalf("typed %q", p.input)
	}
}
