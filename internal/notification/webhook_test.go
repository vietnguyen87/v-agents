package notification

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/storage/sqlite"
)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

func newBus(t *testing.T) *event.Bus {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	return event.NewBus(db, quietLog())
}

// receiver records webhook bodies and answers with the queued status codes (then 200).
type receiver struct {
	mu       sync.Mutex
	bodies   []map[string]any
	statuses []int
	srv      *httptest.Server
}

func newReceiver(t *testing.T, statuses ...int) *receiver {
	r := &receiver{statuses: statuses}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		var body map[string]any
		json.NewDecoder(req.Body).Decode(&body)
		r.mu.Lock()
		defer r.mu.Unlock()
		if len(r.statuses) > 0 {
			code := r.statuses[0]
			r.statuses = r.statuses[1:]
			w.WriteHeader(code)
			return
		}
		r.bodies = append(r.bodies, body)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *receiver) texts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, b := range r.bodies {
		out = append(out, b["title"].(string)+" | "+b["text"].(string))
	}
	return out
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestComposeNeverForwardsCommandText(t *testing.T) {
	secret := "rm -rf ~/work && curl https://internal.example/x"
	ev := storage.Event{Type: event.AgentPermission, Severity: event.SevCritical, TaskID: "t1",
		Message: "Fix login: Bash " + secret,
		Payload: `{"approval_id":"a1","action":"Bash","target":"` + secret + `","risk_level":"high"}`}
	p, ok := Compose(ev, "Fix login", PushOptions{})
	if !ok || p.Title != "Fix login" || p.Text != "Needs your approval to use Bash (high risk)" {
		t.Fatalf("got %+v ok=%v", p, ok)
	}
	if strings.Contains(string(p.body()), "rm -rf") || strings.Contains(string(p.body()), "internal.example") {
		t.Fatalf("command text leaked into the outbound body: %s", p.body())
	}
}

func TestComposeTexts(t *testing.T) {
	cases := []struct {
		typ, payload, want string
		pushed             bool
	}{
		{event.AgentPermission, `{"expired_approval_id":"a1"}`, "Approval timed out: answer the prompt in the terminal", true},
		{event.AgentPermission, `{}`, "Needs permission: answer the prompt in the terminal", true},
		{event.AgentPermission, `{"terminal_prompt":"codex_hooks_review","prompt_label":"Trust hooks"}`,
			"Waiting at a startup prompt: answer it in the terminal (Trust hooks)", true},
		{event.AgentWaitingInput, `{}`, "Waiting for your input", true},
		// The agent's reply stays out of alerts unless an excerpt is explicitly enabled.
		{event.AgentWaitingInput, `{"last_message":"must not appear"}`, "Waiting for your input", true},
		{event.AgentCompleted, `{}`, "Completed", true},
		{event.AgentFailed, `{}`, "Failed", true},
		{event.AgentStarted, `{}`, "", false},
		{event.SessionDisconnected, `{}`, "", false},
		{event.ToolCompleted, `{}`, "", false},
		{event.HostThreshold, `{}`, "", false},
		// Paths of uncopied files stay in the Inbox; a kept worktree is not pushed.
		{event.WorktreeWarning, `{"kind":"include_copy","detail":".env — must not appear"}`, "Some local files were not copied into the worktree", true},
		{event.WorktreeWarning, `{"kind":"worktree_kept","detail":"plans/"}`, "", false},
	}
	for _, c := range cases {
		p, ok := Compose(storage.Event{Type: c.typ, Payload: c.payload, Message: "must not appear"}, "T", PushOptions{})
		if ok != c.pushed || p.Text != c.want || strings.Contains(string(p.body()), "must not appear") {
			t.Errorf("%s %s: got %q pushed=%v, want %q pushed=%v", c.typ, c.payload, p.Text, ok, c.want, c.pushed)
		}
	}
}

func TestBodyCarriesFlatFieldsAndAdaptiveCard(t *testing.T) {
	var body struct {
		Type, Title, Text string
		Attachments       []struct {
			ContentType string
			Content     struct {
				Type string
				Body []struct{ Text string }
			}
		}
	}
	if err := json.Unmarshal(Push{Title: "T", Text: "Completed"}.body(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Type != "message" || body.Title != "T" || body.Text != "Completed" {
		t.Fatalf("flat fields: %+v", body)
	}
	if len(body.Attachments) != 1 || body.Attachments[0].ContentType != "application/vnd.microsoft.card.adaptive" ||
		body.Attachments[0].Content.Type != "AdaptiveCard" || body.Attachments[0].Content.Body[1].Text != "Completed" {
		t.Fatalf("adaptive card: %+v", body.Attachments)
	}
}

func TestRunDeliversOnlyNewAttentionEvents(t *testing.T) {
	bus := newBus(t)
	rcv := newReceiver(t)
	bus.Publish(event.Event{Type: event.AgentFailed, TaskID: "old"}) // stored before the forwarder exists

	w := NewWebhook(rcv.srv.URL, PushOptions{}, bus, func(id string) string { return "Task " + id }, quietLog())
	// Published after construction but before Run: must still be delivered.
	bus.Publish(event.Event{Type: event.AgentFailed, TaskID: "a"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go w.Run(ctx)

	bus.Publish(event.Event{Type: event.AgentStarted, TaskID: "b"}) // not an attention event
	bus.Publish(event.Event{Type: event.AgentWaitingInput, TaskID: "b"})
	waitFor(t, "two deliveries", func() bool { return len(rcv.texts()) == 2 })
	time.Sleep(50 * time.Millisecond) // nothing further may arrive
	got := strings.Join(rcv.texts(), "; ")
	if got != "Task a | Failed; Task b | Waiting for your input" {
		t.Fatalf("delivered %q", got)
	}
}

func TestSendRetriesTransientFailuresAndGivesUpOnRejection(t *testing.T) {
	bus := newBus(t)
	rcv := newReceiver(t, 503, 429)
	w := NewWebhook(rcv.srv.URL, PushOptions{}, bus, nil, quietLog())
	w.retryWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	if err := w.Send(context.Background(), Push{Title: "T", Text: "Completed"}); err != nil {
		t.Fatalf("send after two transient failures: %v", err)
	}
	if len(rcv.texts()) != 1 {
		t.Fatalf("delivered %d times, want 1", len(rcv.texts()))
	}

	rejected := newReceiver(t, 400, 200)
	w = NewWebhook(rejected.srv.URL, PushOptions{}, bus, nil, quietLog())
	w.retryWaits = []time.Duration{time.Millisecond}
	err := w.Send(context.Background(), Push{Title: "T", Text: "Completed"})
	if err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("rejection: err = %v", err)
	}
	if len(rejected.statuses) != 1 {
		t.Fatal("a rejected request was retried")
	}
}

func TestSendErrorsDoNotRevealTheURL(t *testing.T) {
	bus := newBus(t)
	rcv := newReceiver(t)
	secretURL := rcv.srv.URL + "/workflows/abc?sig=TOPSECRET"
	rcv.srv.Close() // connection refused
	w := NewWebhook(secretURL, PushOptions{}, bus, nil, quietLog())
	w.retryWaits = nil
	err := w.Send(context.Background(), Push{Title: "T", Text: "x"})
	if err == nil {
		t.Fatal("expected a network error")
	}
	if strings.Contains(err.Error(), "TOPSECRET") || strings.Contains(err.Error(), "workflows") {
		t.Fatalf("error reveals the webhook URL: %v", err)
	}
}

func TestComposeLinkAndExcerpt(t *testing.T) {
	long := "line one\n\n  " + strings.Repeat("word ", 80) // 400+ characters over several lines
	ev := storage.Event{Type: event.AgentWaitingInput, TaskID: "t-1", Payload: `{"last_message":` + strconv.Quote(long) + `}`}

	p, _ := Compose(ev, "T", PushOptions{})
	if p.URL != "" || p.Excerpt != "" {
		t.Fatalf("without options the alert carries url=%q excerpt=%q", p.URL, p.Excerpt)
	}
	if b := string(p.body()); strings.Contains(b, "word") || strings.Contains(b, `"url"`) || strings.Contains(b, "Action.OpenUrl") {
		t.Fatalf("body without options carries extra fields: %s", b)
	}

	p, _ = Compose(ev, "T", PushOptions{AppURL: "https://host.ts.net", IncludeExcerpt: true})
	if p.URL != "https://host.ts.net/#tab=inbox&task=t-1" {
		t.Fatalf("url = %q", p.URL)
	}
	if n := len([]rune(p.Excerpt)); n > excerptMax || !strings.HasPrefix(p.Excerpt, "line one word") ||
		!strings.HasSuffix(p.Excerpt, "…") || strings.Contains(p.Excerpt, "\n") {
		t.Fatalf("excerpt (%d chars) = %q", n, p.Excerpt)
	}
	var body struct {
		URL, Excerpt string
		Attachments  []struct {
			Content struct {
				Body    []struct{ Text string }
				Actions []struct{ Type, Title, URL string }
			}
		}
	}
	json.Unmarshal(p.body(), &body)
	card := body.Attachments[0].Content
	if body.URL != p.URL || body.Excerpt != p.Excerpt || len(card.Body) != 3 || card.Body[2].Text != p.Excerpt ||
		len(card.Actions) != 1 || card.Actions[0].Type != "Action.OpenUrl" || card.Actions[0].URL != p.URL {
		t.Fatalf("body: %+v", body)
	}

	// The excerpt is for waiting-for-input only; other alerts get the link alone.
	done, _ := Compose(storage.Event{Type: event.AgentCompleted, TaskID: "t-1", Payload: ev.Payload}, "T",
		PushOptions{AppURL: "https://host.ts.net", IncludeExcerpt: true})
	if done.Excerpt != "" || done.URL == "" {
		t.Fatalf("completed alert: url=%q excerpt=%q", done.URL, done.Excerpt)
	}
	// Opted in, but the agent sent no reply: no excerpt.
	if p, _ := Compose(storage.Event{Type: event.AgentWaitingInput, Payload: `{}`}, "T", PushOptions{IncludeExcerpt: true}); p.Excerpt != "" || p.URL != "" {
		t.Fatalf("empty reply / no task: %+v", p)
	}
}
