package notification

import (
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

func TestComposeNeverForwardsCommandText(t *testing.T) {
	secret := "rm -rf ~/work && curl https://internal.example/x"
	ev := domain.Event{Type: event.AgentPermission, Severity: event.SevCritical, TaskID: "t1",
		Message: "Fix login: Bash " + secret,
		Payload: `{"approval_id":"a1","action":"Bash","target":"` + secret + `","risk_level":"high"}`}
	p, ok := Compose(ev, "Fix login", PushOptions{})
	if !ok || p.Title != "Fix login" || p.Text != "Needs your approval to use Bash (high risk)" {
		t.Fatalf("got %+v ok=%v", p, ok)
	}
	if strings.Contains(fmt.Sprintf("%+v", p), "rm -rf") || strings.Contains(fmt.Sprintf("%+v", p), "internal.example") {
		t.Fatalf("command text leaked into the alert: %+v", p)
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
		p, ok := Compose(domain.Event{Type: c.typ, Payload: c.payload, Message: "must not appear"}, "T", PushOptions{})
		if ok != c.pushed || p.Text != c.want || strings.Contains(fmt.Sprintf("%+v", p), "must not appear") {
			t.Errorf("%s %s: got %q pushed=%v, want %q pushed=%v", c.typ, c.payload, p.Text, ok, c.want, c.pushed)
		}
	}
}

func TestComposeLinkAndExcerpt(t *testing.T) {
	long := "line one\n\n  " + strings.Repeat("word ", 80) // 400+ characters over several lines
	ev := domain.Event{Type: event.AgentWaitingInput, TaskID: "t-1", Payload: `{"last_message":` + strconv.Quote(long) + `}`}

	p, _ := Compose(ev, "T", PushOptions{})
	if p.URL != "" || p.Excerpt != "" {
		t.Fatalf("without options the alert carries url=%q excerpt=%q", p.URL, p.Excerpt)
	}
	p, _ = Compose(ev, "T", PushOptions{AppURL: "https://host.ts.net", IncludeExcerpt: true})
	if p.URL != "https://host.ts.net/#tab=inbox&task=t-1" {
		t.Fatalf("url = %q", p.URL)
	}
	if n := len([]rune(p.Excerpt)); n > excerptMax || !strings.HasPrefix(p.Excerpt, "line one word") ||
		!strings.HasSuffix(p.Excerpt, "…") || strings.Contains(p.Excerpt, "\n") {
		t.Fatalf("excerpt (%d chars) = %q", n, p.Excerpt)
	}
	// The excerpt is for waiting-for-input only; other alerts get the link alone.
	done, _ := Compose(domain.Event{Type: event.AgentCompleted, TaskID: "t-1", Payload: ev.Payload}, "T",
		PushOptions{AppURL: "https://host.ts.net", IncludeExcerpt: true})
	if done.Excerpt != "" || done.URL == "" {
		t.Fatalf("completed alert: url=%q excerpt=%q", done.URL, done.Excerpt)
	}
	// Opted in, but the agent sent no reply: no excerpt.
	if p, _ := Compose(domain.Event{Type: event.AgentWaitingInput, Payload: `{}`}, "T", PushOptions{IncludeExcerpt: true}); p.Excerpt != "" || p.URL != "" {
		t.Fatalf("empty reply / no task: %+v", p)
	}
}

// A quiet task's alert carries fixed text and the minutes only: the compared screen and
// the event message stay on the host.
func TestComposeStalledTask(t *testing.T) {
	ev := domain.Event{Type: event.AgentStalled, TaskID: "t-1", Severity: event.SevWarning,
		Message: "must not appear", Payload: `{"quiet_minutes":5}`}
	p, ok := Compose(ev, "T", PushOptions{AppURL: "https://host.ts.net", IncludeExcerpt: true})
	if !ok || p.Text != "No activity for 5 min" || p.Excerpt != "" || p.URL != "https://host.ts.net/#tab=inbox&task=t-1" ||
		strings.Contains(fmt.Sprintf("%+v", p), "must not appear") {
		t.Fatalf("got %+v ok=%v", p, ok)
	}
	if p, _ := Compose(domain.Event{Type: event.AgentStalled, Payload: `{}`}, "T", PushOptions{}); p.Text != "No activity" {
		t.Fatalf("without minutes: %q", p.Text)
	}
}
