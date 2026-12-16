package webhook

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/notification"
)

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

func TestBodyCarriesFlatFieldsAndAdaptiveCard(t *testing.T) {
	var got struct {
		Type, Title, Text string
		Attachments       []struct {
			ContentType string
			Content     struct {
				Type string
				Body []struct{ Text string }
			}
		}
	}
	if err := json.Unmarshal(body(notification.Push{Title: "T", Text: "Completed"}), &got); err != nil {
		t.Fatal(err)
	}
	if got.Type != "message" || got.Title != "T" || got.Text != "Completed" {
		t.Fatalf("flat fields: %+v", got)
	}
	if len(got.Attachments) != 1 || got.Attachments[0].ContentType != "application/vnd.microsoft.card.adaptive" ||
		got.Attachments[0].Content.Type != "AdaptiveCard" || got.Attachments[0].Content.Body[1].Text != "Completed" {
		t.Fatalf("adaptive card: %+v", got.Attachments)
	}
}

func TestSendRetriesTransientFailuresAndGivesUpOnRejection(t *testing.T) {
	rcv := newReceiver(t, 503, 429)
	w := New(rcv.srv.URL, false)
	w.retryWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	if reached, err := w.Send(context.Background(), notification.Push{Title: "T", Text: "Completed"}); err != nil || !reached {
		t.Fatalf("send after two transient failures: reached %v, err %v", reached, err)
	}
	if len(rcv.texts()) != 1 {
		t.Fatalf("delivered %d times, want 1", len(rcv.texts()))
	}

	rejected := newReceiver(t, 400, 200)
	w = New(rejected.srv.URL, false)
	w.retryWaits = []time.Duration{time.Millisecond}
	reached, err := w.Send(context.Background(), notification.Push{Title: "T", Text: "Completed"})
	if reached || err == nil || !strings.Contains(err.Error(), "400") {
		t.Fatalf("rejection: err = %v", err)
	}
	if len(rejected.statuses) != 1 {
		t.Fatal("a rejected request was retried")
	}
}

func TestSendErrorsDoNotRevealTheURL(t *testing.T) {
	rcv := newReceiver(t)
	secretURL := rcv.srv.URL + "/workflows/abc?sig=TOPSECRET"
	rcv.srv.Close() // connection refused
	w := New(secretURL, false)
	w.retryWaits = nil
	_, err := w.Send(context.Background(), notification.Push{Title: "T", Text: "x"})
	if err == nil {
		t.Fatal("expected a network error")
	}
	if strings.Contains(err.Error(), "TOPSECRET") || strings.Contains(err.Error(), "workflows") {
		t.Fatalf("error reveals the webhook URL: %v", err)
	}
}

// The excerpt and the link reach Teams only as the user configured them: the excerpt
// needs notifications.include_excerpt, the link comes with the alert.
func TestSendCarriesLinkAndExcerptOnlyWhenEnabled(t *testing.T) {
	p := notification.Push{Title: "T", Text: "Waiting for your input", URL: "https://host.ts.net/#tab=inbox&task=t-1",
		Excerpt: "private reply"}
	off := newReceiver(t)
	if reached, err := New(off.srv.URL, false).Send(context.Background(), p); !reached || err != nil {
		t.Fatal(err)
	}
	off.mu.Lock()
	if _, has := off.bodies[0]["excerpt"]; has || off.bodies[0]["url"] != p.URL {
		t.Fatalf("excerpt off: body %v", off.bodies[0])
	}
	off.mu.Unlock()

	on := newReceiver(t)
	New(on.srv.URL, true).Send(context.Background(), p)
	var got struct {
		URL, Excerpt string
		Attachments  []struct {
			Content struct {
				Body    []struct{ Text string }
				Actions []struct{ Type, Title, URL string }
			}
		}
	}
	on.mu.Lock()
	raw, _ := json.Marshal(on.bodies[0])
	on.mu.Unlock()
	json.Unmarshal(raw, &got)
	card := got.Attachments[0].Content
	if got.URL != p.URL || got.Excerpt != p.Excerpt || len(card.Body) != 3 || card.Body[2].Text != p.Excerpt ||
		len(card.Actions) != 1 || card.Actions[0].Type != "Action.OpenUrl" || card.Actions[0].URL != p.URL {
		t.Fatalf("body: %+v", got)
	}

	plain, _ := json.Marshal(json.RawMessage(body(notification.Push{Title: "T", Text: "x"})))
	if b := string(plain); strings.Contains(b, `"url"`) || strings.Contains(b, "Action.OpenUrl") || strings.Contains(b, "excerpt") {
		t.Fatalf("body without link or excerpt carries extra fields: %s", b)
	}
}
