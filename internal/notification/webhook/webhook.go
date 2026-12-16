// Package webhook sends alerts to an outbound HTTPS endpoint, such as a Teams workflow.
package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"time"

	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/notification"
)

// body renders p as JSON. The flat fields suit a hand-built flow; the adaptive-card
// attachment is the shape Teams "webhook request received" workflow templates post as is.
func body(p notification.Push) []byte {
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

// Webhook posts alerts to one outbound HTTPS endpoint (a Teams workflow). It is a
// notification.Sender: the alert loop decides when it is used.
type Webhook struct {
	url            string
	includeExcerpt bool
	client         *http.Client
	// retryWaits are the pauses before each retry of a failed delivery.
	retryWaits []time.Duration
}

// New returns a sender for endpoint with the standard retry schedule. includeExcerpt is
// the user's choice (notifications.include_excerpt) to let alerts carry the start of the
// agent's reply; without it the excerpt is dropped before sending.
func New(endpoint string, includeExcerpt bool) *Webhook {
	return &Webhook{
		url:            endpoint,
		includeExcerpt: includeExcerpt,
		client:         &http.Client{Timeout: 10 * time.Second},
		retryWaits:     []time.Duration{2 * time.Second, 10 * time.Second, 30 * time.Second},
	}
}

// SendTest posts one sample message to endpoint without retries, so a newly configured
// destination can be checked from the command line. With appURL set, the sample links to
// the Inbox, so the link can be tried from the phone too.
func SendTest(ctx context.Context, endpoint, appURL string) error {
	w := &Webhook{url: endpoint, client: &http.Client{Timeout: 10 * time.Second}}
	return w.deliver(ctx, notification.Push{Title: "V-Agents", Text: "Test notification: the webhook works",
		Severity: event.SevInfo, EventType: "test", URL: notification.InboxLink(appURL, "")})
}

// Send delivers p (a notification.Sender) and reports whether the endpoint accepted it.
// The excerpt is dropped unless the user opted in.
func (w *Webhook) Send(ctx context.Context, p notification.Push) (reached bool, err error) {
	if !w.includeExcerpt {
		p.Excerpt = ""
	}
	if err := w.deliver(ctx, p); err != nil {
		return false, err
	}
	return true, nil
}

// deliver posts p, retrying network errors and 429/5xx answers. Returned errors never
// contain the endpoint URL, which is a secret.
func (w *Webhook) deliver(ctx context.Context, p notification.Push) error {
	raw := body(p)
	var err error
	for attempt := 0; ; attempt++ {
		var retry bool
		retry, err = w.post(ctx, raw)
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
