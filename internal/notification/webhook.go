package notification

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/storage"
)

// pushTypes are the events worth interrupting the user for while the app is closed:
// each one asks for, or ends, the user's involvement in a task. session.disconnected
// is left out because agent.failed always follows it.
var pushTypes = []string{
	event.AgentPermission, event.AgentApproval, event.AgentWaitingInput,
	event.AgentCompleted, event.AgentFailed,
}

// Push is the outbound message. It deliberately carries only the task title and what
// kind of attention is needed: commands, paths and agent output stay on the host.
type Push struct {
	Title     string
	Text      string
	Severity  string
	EventType string
	TaskID    string
}

// Compose builds the outbound message for ev, or reports false when ev is not pushed.
// ev.Message is never forwarded: it can contain the command or file an agent asked
// permission for.
func Compose(ev storage.Event, taskTitle string) (Push, bool) {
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
	case event.AgentCompleted:
		p.Text = "Completed"
	case event.AgentFailed:
		p.Text = "Failed"
	default:
		return Push{}, false
	}
	return p, true
}

// body renders p as JSON. The flat fields suit a hand-built flow; the adaptive-card
// attachment is the shape Teams "webhook request received" workflow templates post as is.
func (p Push) body() []byte {
	raw, _ := json.Marshal(map[string]any{
		"type": "message", "title": p.Title, "text": p.Text,
		"severity": p.Severity, "event_type": p.EventType, "task_id": p.TaskID,
		"attachments": []map[string]any{{
			"contentType": "application/vnd.microsoft.card.adaptive",
			"content": map[string]any{
				"$schema": "http://adaptivecards.io/schemas/adaptive-card.json",
				"type":    "AdaptiveCard", "version": "1.4",
				"body": []map[string]any{
					{"type": "TextBlock", "text": p.Title, "weight": "Bolder", "wrap": true},
					{"type": "TextBlock", "text": p.Text, "wrap": true},
				},
			},
		}},
	})
	return raw
}

// Webhook forwards attention-worthy events to one outbound HTTPS endpoint.
type Webhook struct {
	url    string
	bus    *event.Bus
	title  func(taskID string) string
	log    *slog.Logger
	client *http.Client
	// retryWaits are the pauses before each retry of a failed delivery.
	retryWaits []time.Duration
	// cursor is the newest event already handled; fixed at construction so events
	// published before Run starts (restart recovery) are still delivered.
	cursor int64
}

// NewWebhook returns a forwarder that starts after the events already stored.
// title resolves a task id to its title; it may return "".
func NewWebhook(endpoint string, bus *event.Bus, title func(string) string, log *slog.Logger) *Webhook {
	return &Webhook{
		url: endpoint, bus: bus, title: title, log: log,
		client:     &http.Client{Timeout: 10 * time.Second},
		retryWaits: []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second},
		cursor:     bus.LatestSeq(),
	}
}

// SendTest posts one sample message to endpoint without retries, so a newly configured
// destination can be checked from the command line.
func SendTest(ctx context.Context, endpoint string) error {
	w := &Webhook{url: endpoint, client: &http.Client{Timeout: 10 * time.Second}}
	return w.Send(ctx, Push{Title: "Agent Control Center", Text: "Test notification: the webhook works", Severity: event.SevInfo, EventType: "test"})
}

// Run delivers events until ctx is cancelled. A live subscription that falls behind
// (slow endpoint) is replaced and the gap is replayed from the database by cursor.
func (w *Webhook) Run(ctx context.Context) {
	for ctx.Err() == nil {
		sub := w.bus.Subscribe()
		w.replay(ctx)
		w.pump(ctx, sub)
		w.bus.Unsubscribe(sub)
	}
}

func (w *Webhook) replay(ctx context.Context) {
	const page = 1000
	for ctx.Err() == nil {
		missed, err := w.bus.List(event.Query{SinceSeq: w.cursor, Types: pushTypes, Limit: page})
		if err != nil {
			w.log.Warn("push webhook: reading missed events failed", "err", err)
			return
		}
		for _, ev := range missed {
			w.handle(ctx, ev)
		}
		if len(missed) < page {
			return
		}
	}
}

func (w *Webhook) pump(ctx context.Context, sub *event.Subscriber) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.Lagged:
			return
		case ev := <-sub.C:
			w.handle(ctx, ev)
		}
	}
}

func (w *Webhook) handle(ctx context.Context, ev storage.Event) {
	if ev.Seq <= w.cursor {
		return
	}
	w.cursor = ev.Seq
	title := ""
	if ev.TaskID != "" && w.title != nil {
		title = w.title(ev.TaskID)
	}
	p, ok := Compose(ev, title)
	if !ok {
		return
	}
	if err := w.Send(ctx, p); err != nil {
		w.log.Warn("push webhook: delivery dropped", "event", ev.Type, "seq", ev.Seq, "err", err)
	}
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
