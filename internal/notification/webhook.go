package notification

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/storage"
)

// pushTypes are the events worth interrupting the user for while the app is closed:
// each one asks for, or ends, the user's involvement in a task. session.disconnected
// is left out because agent.failed always follows it.
var pushTypes = []string{
	event.AgentPermission, event.AgentApproval, event.AgentWaitingInput,
	event.AgentCompleted, event.AgentFailed, event.WorktreeWarning,
}

// Push is the outbound message. It carries the task title, what kind of attention is
// needed and, when configured, a link made of ids: commands and paths stay on the host.
// Agent output leaves only as Excerpt, and only when the user opted in.
type Push struct {
	Title     string
	Text      string
	Severity  string
	EventType string
	TaskID    string
	URL       string // web app link to the task's Inbox item; empty without app_url
	Excerpt   string // start of the agent's last reply; empty unless include_excerpt is on
}

// PushOptions are the user's choices for what an alert may carry beyond its fixed text.
type PushOptions struct {
	AppURL         string // validated https://host, no trailing slash
	IncludeExcerpt bool
}

// excerptMax caps, in characters, the agent text an alert may carry.
const excerptMax = 280

// InboxLink returns the web app address that opens the Inbox at taskID's newest item,
// or the Inbox itself when taskID is empty.
func InboxLink(appURL, taskID string) string {
	if appURL == "" {
		return ""
	}
	link := appURL + "/#tab=inbox"
	if taskID != "" {
		link += "&task=" + url.QueryEscape(taskID)
	}
	return link
}

// excerpt flattens an (already redacted) agent reply to one line of at most excerptMax
// characters, ending in "…" when cut.
func excerpt(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	if len(r) <= excerptMax {
		return string(r)
	}
	return strings.TrimSpace(string(r[:excerptMax-1])) + "…"
}

// Compose builds the outbound message for ev, or reports false when ev is not pushed.
// ev.Message is never forwarded: it can contain the command or file an agent asked
// permission for.
func Compose(ev storage.Event, taskTitle string, opt PushOptions) (Push, bool) {
	p := Push{Title: taskTitle, Severity: ev.Severity, EventType: ev.Type, TaskID: ev.TaskID}
	if p.Title == "" {
		p.Title = "Agent task"
	}
	var payload map[string]any
	_ = json.Unmarshal([]byte(ev.Payload), &payload)
	switch ev.Type {
	case event.AgentPermission, event.AgentApproval:
		switch {
		case payload["approval_id"] != nil:
			p.Text = "Needs your approval"
			if tool, _ := payload["action"].(string); tool != "" {
				p.Text += " to use " + tool
			}
			if risk, _ := payload["risk_level"].(string); risk == "high" {
				p.Text += " (high risk)"
			}
		case payload["expired_approval_id"] != nil:
			p.Text = "Approval timed out: answer the prompt in the terminal"
		case payload["terminal_prompt"] != nil:
			// The label is fixed provider text (agent.TerminalPrompt), not agent output.
			p.Text = "Waiting at a startup prompt: answer it in the terminal"
			if label, _ := payload["prompt_label"].(string); label != "" {
				p.Text += " (" + label + ")"
			}
		default:
			p.Text = "Needs permission: answer the prompt in the terminal"
		}
	case event.AgentWaitingInput:
		p.Text = "Waiting for your input"
		if opt.IncludeExcerpt {
			// last_message was redacted when the hook arrived (task.lastMessagePayload).
			msg, _ := payload["last_message"].(string)
			p.Excerpt = excerpt(msg)
		}
	case event.AgentCompleted:
		p.Text = "Completed"
	case event.AgentFailed:
		p.Text = "Failed"
	case event.WorktreeWarning:
		// Only a failed copy at launch is pushed, without paths; a worktree kept on
		// archive is the user's own action and stays in the Inbox.
		if kind, _ := payload["kind"].(string); kind != "include_copy" {
			return Push{}, false
		}
		p.Text = "Some local files were not copied into the worktree"
	default:
		return Push{}, false
	}
	if ev.TaskID != "" {
		p.URL = InboxLink(opt.AppURL, ev.TaskID)
	}
	return p, true
}

// body renders p as JSON. The flat fields suit a hand-built flow; the adaptive-card
// attachment is the shape Teams "webhook request received" workflow templates post as is.
func (p Push) body() []byte {
	blocks := []map[string]any{
		{"type": "TextBlock", "text": p.Title, "weight": "Bolder", "wrap": true},
		{"type": "TextBlock", "text": p.Text, "wrap": true},
	}
	card := map[string]any{
		"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
		"type":    "AdaptiveCard", "version": "1.4",
	}
	msg := map[string]any{
		"type": "message", "title": p.Title, "text": p.Text,
		"severity": p.Severity, "event_type": p.EventType, "task_id": p.TaskID,
	}
	if p.Excerpt != "" {
		msg["excerpt"] = p.Excerpt
		blocks = append(blocks, map[string]any{"type": "TextBlock", "text": p.Excerpt, "wrap": true, "isSubtle": true})
	}
	if p.URL != "" {
		msg["url"] = p.URL
		card["actions"] = []map[string]any{{"type": "Action.OpenUrl", "title": "Open in app", "url": p.URL}}
	}
	card["body"] = blocks
	msg["attachments"] = []map[string]any{{"contentType": "application/vnd.microsoft.card.adaptive", "content": card}}
	raw, _ := json.Marshal(msg)
	return raw
}

// Webhook posts alerts to one outbound HTTPS endpoint (a Teams workflow). The alert
// loop in alerts.go decides when it is used.
type Webhook struct {
	url    string
	client *http.Client
	// retryWaits are the pauses before each retry of a failed delivery.
	retryWaits []time.Duration
}

// NewWebhook returns a sender for endpoint with the standard retry schedule.
func NewWebhook(endpoint string) *Webhook {
	return &Webhook{
		url:        endpoint,
		client:     &http.Client{Timeout: 10 * time.Second},
		retryWaits: []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second},
	}
}

// SendTest posts one sample message to endpoint without retries, so a newly configured
// destination can be checked from the command line. With appURL set, the sample links to
// the Inbox, so the link can be tried from the phone too.
func SendTest(ctx context.Context, endpoint, appURL string) error {
	w := &Webhook{url: endpoint, client: &http.Client{Timeout: 10 * time.Second}}
	return w.Send(ctx, Push{Title: "Agent Control Center", Text: "Test notification: the webhook works", Severity: event.SevInfo,
		EventType: "test", URL: InboxLink(appURL, "")})
}

// Send posts p, retrying network errors and 429/5xx answers. Returned errors never
// contain the endpoint URL, which is a secret.
func (w *Webhook) Send(ctx context.Context, p Push) error {
	body := p.body()
	var err error
	for attempt := 0; ; attempt++ {
		var retry bool
		retry, err = w.post(ctx, body)
		if err == nil || !retry || attempt >= len(w.retryWaits) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(w.retryWaits[attempt]):
		}
	}
}

func (w *Webhook) post(ctx context.Context, body []byte) (retry bool, err error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.url, bytes.NewReader(body))
	if err != nil {
		return false, errors.New("invalid webhook URL")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := w.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // drop the URL that url.Error would print
		}
		return true, err
	}
	resp.Body.Close()
	if resp.StatusCode < 300 {
		return false, nil
	}
	retry = resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500
	return retry, fmt.Errorf("webhook answered HTTP %d", resp.StatusCode)
}
