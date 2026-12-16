package notification

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

// memSource is an in-memory EventSource: publish stores an event and offers it to live
// subscribers.
type memSource struct {
	mu     sync.Mutex
	events []domain.Event
	subs   []*event.Subscriber
}

func (s *memSource) publish(typ, taskID, payload string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ev := domain.Event{Seq: int64(len(s.events)) + 1, Type: typ, TaskID: taskID, Payload: payload}
	s.events = append(s.events, ev)
	for _, sub := range s.subs {
		sub.C <- ev
	}
}

func (s *memSource) Subscribe() *event.Subscriber {
	s.mu.Lock()
	defer s.mu.Unlock()
	sub := &event.Subscriber{C: make(chan domain.Event, 16), Lagged: make(chan struct{})}
	s.subs = append(s.subs, sub)
	return sub
}

func (s *memSource) Unsubscribe(sub *event.Subscriber) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.subs = slices.DeleteFunc(s.subs, func(x *event.Subscriber) bool { return x == sub })
}

func (s *memSource) List(_ context.Context, q event.Query) ([]domain.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []domain.Event
	for _, e := range s.events {
		if e.Seq > q.SinceSeq && (len(q.Types) == 0 || slices.Contains(q.Types, e.Type)) {
			out = append(out, e)
		}
	}
	return out, nil
}

func (s *memSource) LatestSeq(context.Context) int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(len(s.events))
}

// memSender records what it was asked to send and answers with reached/err.
type memSender struct {
	mu      sync.Mutex
	got     []Push
	reached bool
	err     error
}

func (m *memSender) Send(_ context.Context, p Push) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.got = append(m.got, p)
	return m.reached, m.err
}

func (m *memSender) texts() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, p := range m.got {
		out = append(out, p.Title+" | "+p.Text)
	}
	return out
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func runAlerts(t *testing.T, a *Alerts) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { a.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
}

func TestRunDeliversOnlyNewAttentionEvents(t *testing.T) {
	src := &memSource{}
	out := &memSender{reached: true}
	src.publish(event.AgentFailed, "old", "{}") // stored before the loop exists

	a := NewAlerts(src, func(id string) string { return "Task " + id }, PushOptions{}, []Sender{out}, quietLog())
	// Published after construction but before Run: must still be delivered.
	src.publish(event.AgentFailed, "a", "{}")
	runAlerts(t, a)

	src.publish(event.AgentStarted, "b", "{}") // not an attention event
	src.publish(event.AgentWaitingInput, "b", "{}")
	waitFor(t, "two deliveries", func() bool { return len(out.texts()) == 2 })
	time.Sleep(50 * time.Millisecond) // nothing further may arrive
	if got := strings.Join(out.texts(), "; "); got != "Task a | Failed; Task b | Waiting for your input" {
		t.Fatalf("delivered %q", got)
	}
}

// Senders are tried in order; the first that reaches a device ends the alert, so the
// webhook is used only when push reached no device or failed.
func TestSendersFallBackInOrder(t *testing.T) {
	cases := []struct {
		name          string
		push          *memSender
		wantFallbacks int
	}{
		{"push reached a device", &memSender{reached: true}, 0},
		{"push reached no device", &memSender{}, 1},
		{"push failed", &memSender{err: errors.New("every send failed")}, 1},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			src := &memSource{}
			hook := &memSender{reached: true}
			runAlerts(t, NewAlerts(src, func(string) string { return "Fix login" }, PushOptions{}, []Sender{c.push, hook}, quietLog()))
			src.publish(event.AgentCompleted, "t1", "{}")
			waitFor(t, "push attempt", func() bool { return len(c.push.texts()) == 1 })
			time.Sleep(50 * time.Millisecond)
			if got := hook.texts(); len(got) != c.wantFallbacks || (len(got) == 1 && got[0] != "Fix login | Completed") {
				t.Fatalf("webhook got %v, want %d calls", got, c.wantFallbacks)
			}
		})
	}
}

// With an excerpt allowed, senders get it and the Inbox link; dropping it is then each
// sender's own setting.
func TestAlertsComposeLinkAndExcerptForSenders(t *testing.T) {
	src := &memSource{}
	out := &memSender{reached: true}
	runAlerts(t, NewAlerts(src, nil, PushOptions{AppURL: "https://host.ts.net", IncludeExcerpt: true}, []Sender{out}, quietLog()))
	src.publish(event.AgentWaitingInput, "t1", `{"last_message":"which test first?"}`)
	waitFor(t, "delivery", func() bool { return len(out.texts()) == 1 })
	out.mu.Lock()
	defer out.mu.Unlock()
	p := out.got[0]
	if p.Excerpt != "which test first?" || p.URL != "https://host.ts.net/#tab=inbox&task=t1" || p.Title != "Agent task" {
		t.Fatalf("push %+v", p)
	}
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// With no destination allowed to carry it, no sender ever receives the agent's reply.
func TestAlertsNeverHandOutExcerptWhenNoSenderMayCarryIt(t *testing.T) {
	src := &memSource{}
	out := &memSender{reached: true}
	runAlerts(t, NewAlerts(src, nil, PushOptions{}, []Sender{out}, quietLog()))
	src.publish(event.AgentWaitingInput, "t1", `{"last_message":"private reply"}`)
	waitFor(t, "delivery", func() bool { return len(out.texts()) == 1 })
	out.mu.Lock()
	defer out.mu.Unlock()
	if out.got[0].Excerpt != "" {
		t.Fatalf("sender received the excerpt with every include_excerpt off: %+v", out.got[0])
	}
}
