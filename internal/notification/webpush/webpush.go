// Package webpush sends alerts to subscribed browsers and phones with the Web Push
// protocol (RFC 8030, encrypted per RFC 8291, signed with VAPID per RFC 8292).
package webpush

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/notification"
)

// SubStore is where WebPush finds devices and records delivery results.
type SubStore interface {
	// Active returns the subscriptions usable with the key identified by keyHash.
	Active(ctx context.Context, keyHash string) ([]notification.Sub, error)
	Delete(ctx context.Context, id string) error
	MarkSuccess(ctx context.Context, id string) error
	MarkError(ctx context.Context, id, msg string) error
}

// maxPayload caps the JSON before encryption, leaving room under Apple's 4 KB limit for
// the 86-byte header, delimiter and tag.
const maxPayload = 3800

// WebPush sends alerts to every subscribed device at once.
type WebPush struct {
	store          SubStore
	unread         func() int64
	vapid          *vapid
	keyHash        string
	includeExcerpt bool
	client         *http.Client
	log            *slog.Logger
	// deadline bounds one event's whole fan-out, retries included, so a dead device
	// never delays the next event.
	deadline time.Duration
	// retryWaits are the pauses before each retry of a transient failure.
	retryWaits []time.Duration
}

// New returns a sender signing with key. subject is the VAPID "sub" claim
// (https:// or mailto:); unread returns the Inbox unread count for the app badge.
func New(key *ecdsa.PrivateKey, subject string, includeExcerpt bool, store SubStore, unread func() int64, log *slog.Logger) *WebPush {
	return &WebPush{
		store: store, unread: unread, vapid: newVAPID(key, subject), keyHash: keyHash(publicPoint(key)),
		includeExcerpt: includeExcerpt, log: log,
		client: &http.Client{
			Timeout: 10 * time.Second,
			// A push service never redirects; following one could reach any host.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		deadline:   15 * time.Second,
		retryWaits: []time.Duration{2 * time.Second, 10 * time.Second},
	}
}

// PublicKey is the base64url public point the browser subscribes with.
func (w *WebPush) PublicKey() string { return w.vapid.pub }

// KeyHash identifies the current VAPID key in stored subscriptions.
func (w *WebPush) KeyHash() string { return w.keyHash }

// pushMessage is the encrypted payload the service worker reads.
type pushMessage struct {
	Title string `json:"title"`
	Body  string `json:"body"`
	Tag   string `json:"tag"`
	URL   string `json:"url"`
	Badge int64  `json:"badge"`
}

// delivery is what one event sends to every device.
type delivery struct {
	payload []byte
	ttl     int
	urgency string
	topic   string
}

// prepare renders p for push: relative link, task id as tag and topic, excerpt only when
// enabled for push, delivery hints by kind.
func (w *WebPush) prepare(p notification.Push) (delivery, error) {
	m := pushMessage{Title: p.Title, Body: p.Text, Tag: "agent-control", URL: "/"}
	if p.TaskID != "" {
		m.Tag = p.TaskID
		m.URL = "/#tab=inbox&task=" + url.QueryEscape(p.TaskID)
	}
	if w.unread != nil {
		m.Badge = w.unread()
	}
	excerpt := ""
	if w.includeExcerpt {
		excerpt = p.Excerpt
	}
	payload, err := fitPayload(m, p.Text, excerpt)
	if err != nil {
		return delivery{}, err
	}
	d := delivery{payload: payload, topic: topicFor(p.TaskID)}
	d.ttl, d.urgency = hintsFor(p.EventType)
	return d, nil
}

// fitPayload marshals m with body text (+ excerpt) at most maxPayload bytes, shortening
// the excerpt first, then the title.
func fitPayload(m pushMessage, text, excerpt string) ([]byte, error) {
	ex, title := []rune(excerpt), []rune(m.Title)
	for {
		m.Body, m.Title = text, string(title)
		if len(ex) > 0 {
			m.Body = text + "\n" + string(ex)
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(m); err != nil {
			return nil, err
		}
		raw := bytes.TrimSuffix(buf.Bytes(), []byte("\n"))
		over := len(raw) - maxPayload
		if over <= 0 {
			return raw, nil
		}
		switch {
		case len(ex) > 0:
			ex = cutRunes(ex, over)
		case len(title) > 0:
			title = cutRunes(title, over)
		default:
			return nil, errors.New("push payload too large")
		}
	}
}

// cutRunes drops runes from the end of r until at least n UTF-8 bytes are gone.
func cutRunes(r []rune, n int) []rune {
	for n > 0 && len(r) > 0 {
		n -= len(string(r[len(r)-1]))
		r = r[:len(r)-1]
	}
	return r
}

// hintsFor returns TTL (seconds) and urgency for an event kind: prompts expire fast,
// waiting for input and a stalled task stay relevant for an hour, outcomes for six.
func hintsFor(eventType string) (int, string) {
	switch eventType {
	case event.AgentPermission, event.AgentApproval:
		return 300, "high"
	case event.AgentWaitingInput, event.AgentStalled:
		return 3600, "high"
	default:
		return 21600, "normal"
	}
}

// topicFor returns the task id without dashes (32 hex) so queued alerts for one task
// collapse, or "" when the id has another shape.
func topicFor(taskID string) string {
	t := strings.ReplaceAll(taskID, "-", "")
	if len(t) != 32 {
		return ""
	}
	for _, c := range t {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return ""
		}
	}
	return t
}

// Send delivers p to every active device (a notification.Sender) and reports whether at
// least one accepted it.
func (w *WebPush) Send(ctx context.Context, p notification.Push) (reached bool, err error) {
	return w.Deliver(ctx, p) > 0, nil
}

// Deliver sends p to every active device concurrently and returns how many accepted it.
// The whole fan-out, retries included, ends within the deadline.
func (w *WebPush) Deliver(ctx context.Context, p notification.Push) int {
	subs, err := w.store.Active(ctx, w.keyHash)
	if err != nil {
		w.log.Warn("web push: reading subscriptions failed", "err", err)
		return 0
	}
	if len(subs) == 0 {
		return 0
	}
	d, err := w.prepare(p)
	if err != nil {
		w.log.Warn("web push: building the alert failed", "event", p.EventType, "err", err)
		return 0
	}
	ctx, cancel := context.WithTimeout(ctx, w.deadline)
	defer cancel()
	var delivered atomic.Int64
	var wg sync.WaitGroup
	for _, s := range subs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if w.send(ctx, s, d, true) == nil {
				delivered.Add(1)
			}
		}()
	}
	wg.Wait()
	return int(delivered.Load())
}

// Test sends one sample alert to s without retries and records the outcome like a real
// alert, so the phone shows the push service's answer (e.g. 403 BadJwtToken).
func (w *WebPush) Test(ctx context.Context, s notification.Sub) error {
	d, err := w.prepare(notification.Push{Title: "V-Agents", Text: "Test notification: alerts on this phone work", EventType: "test"})
	if err != nil {
		return err
	}
	d.ttl, d.urgency = 300, "high"
	return w.send(ctx, s, d, false)
}

// sendResult is one push service answer.
type sendResult struct {
	status     int
	reason     string        // Apple's {"reason": ...}, if any
	retryAfter time.Duration // 0 when absent
	err        error         // network error, URL stripped
}

// send delivers d to s, retrying transient failures while ctx allows, and records the
// outcome on the subscription. It returns nil when the push service accepted it.
func (w *WebPush) send(ctx context.Context, s notification.Sub, d delivery, retry bool) error {
	// Delivery results are recorded even after the send's deadline passed.
	rec := context.WithoutCancel(ctx)
	body, err := encryptMessage(s.P256dh, s.Auth, d.payload)
	if err != nil {
		w.markError(rec, s.ID, err.Error())
		return err
	}
	for attempt := 0; ; attempt++ {
		r := w.post(ctx, s.Endpoint, body, d)
		switch {
		case r.err == nil && r.status >= 200 && r.status < 300:
			if err := w.store.MarkSuccess(rec, s.ID); err != nil {
				w.log.Warn("web push: recording success failed", "err", err)
			}
			return nil
		case r.status == http.StatusNotFound || r.status == http.StatusGone ||
			r.status == http.StatusBadRequest && r.reason == "VapidPkHashMismatch":
			// The subscription is gone or was made with another key: it can never work again.
			if err := w.store.Delete(rec, s.ID); err != nil {
				w.log.Warn("web push: deleting a dead subscription failed", "err", err)
			}
			return r.describe()
		}
		transient := r.err != nil || r.status == http.StatusTooManyRequests || r.status >= 500
		if !retry || !transient || attempt >= len(w.retryWaits) || ctx.Err() != nil {
			w.recordFailure(ctx, s.ID, r.describe().Error())
			return r.describe()
		}
		wait := w.retryWaits[attempt]
		if r.retryAfter > 0 {
			left := time.Until(deadlineOf(ctx))
			if r.retryAfter >= left {
				w.recordFailure(ctx, s.ID, r.describe().Error())
				return r.describe()
			}
			wait = r.retryAfter
		}
		select {
		case <-ctx.Done():
			w.recordFailure(ctx, s.ID, r.describe().Error())
			return r.describe()
		case <-time.After(wait):
		}
	}
}

// recordFailure stores msg as the subscription's last error, unless hostd itself is
// stopping: a send cut short by shutdown says nothing about the device.
func (w *WebPush) recordFailure(ctx context.Context, id, msg string) {
	if errors.Is(ctx.Err(), context.Canceled) {
		return
	}
	w.markError(context.WithoutCancel(ctx), id, msg)
}

func (w *WebPush) markError(ctx context.Context, id, msg string) {
	if err := w.store.MarkError(ctx, id, msg); err != nil {
		w.log.Warn("web push: recording an error failed", "err", err)
	}
}

// deadlineOf returns ctx's deadline, or far in the future when it has none.
func deadlineOf(ctx context.Context) time.Time {
	if d, ok := ctx.Deadline(); ok {
		return d
	}
	return time.Now().Add(24 * time.Hour)
}

func (r sendResult) describe() error {
	if r.err != nil {
		return r.err
	}
	msg := "push service answered HTTP " + strconv.Itoa(r.status)
	if r.reason != "" {
		msg += " " + r.reason
	}
	return errors.New(msg)
}

func (w *WebPush) post(ctx context.Context, endpoint string, body []byte, d delivery) sendResult {
	u, err := url.Parse(endpoint)
	if err != nil {
		return sendResult{err: errors.New("invalid push endpoint")}
	}
	// RFC 8292 audience is the origin: no default port, lowercase host.
	auth, err := w.vapid.header(audience(u))
	if err != nil {
		return sendResult{err: fmt.Errorf("signing: %w", err)}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return sendResult{err: errors.New("invalid push endpoint")}
	}
	req.Header.Set("Authorization", auth)
	req.Header.Set("TTL", strconv.Itoa(d.ttl))
	req.Header.Set("Urgency", d.urgency)
	if d.topic != "" {
		req.Header.Set("Topic", d.topic)
	}
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := w.client.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err // drop the endpoint that url.Error would print
		}
		if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
			err = errors.New("timed out")
		}
		return sendResult{err: err}
	}
	defer resp.Body.Close()
	r := sendResult{status: resp.StatusCode}
	if resp.StatusCode >= 300 {
		var reply struct {
			Reason string `json:"reason"`
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		if json.Unmarshal(raw, &reply) == nil && isReasonCode(reply.Reason) {
			r.reason = reply.Reason
		}
		r.retryAfter = parseRetryAfter(resp.Header.Get("Retry-After"))
	}
	return r
}

// audience returns the push service origin for the VAPID "aud" claim, so
// https://Web.Push.Apple.com:443/x signs as https://web.push.apple.com.
func audience(u *url.URL) string {
	host := strings.ToLower(u.Hostname())
	if p := u.Port(); p != "" && p != "443" {
		host = net.JoinHostPort(host, p)
	}
	return u.Scheme + "://" + host
}

// isReasonCode accepts Apple-style reason codes (letters only) so arbitrary response
// text never reaches stored errors.
func isReasonCode(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return false
		}
	}
	return true
}

// parseRetryAfter reads seconds or an HTTP date; 0 when absent or invalid.
func parseRetryAfter(v string) time.Duration {
	if v == "" {
		return 0
	}
	if n, err := strconv.Atoi(v); err == nil && n > 0 {
		return time.Duration(n) * time.Second
	}
	if t, err := http.ParseTime(v); err == nil {
		if d := time.Until(t); d > 0 {
			return d
		}
	}
	return 0
}

// pushHostSuffixes are the push services a subscription may point at.
var pushHostSuffixes = []string{".push.apple.com", ".push.services.mozilla.com", ".notify.windows.com"}

// AllowedEndpoint reports whether raw is a push endpoint hostd may post to: https on the
// default port, a known push service host, no IP literal, no credentials. A token holder
// can register endpoints, so this keeps hostd from being pointed at arbitrary hosts.
func AllowedEndpoint(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Host == "" {
		return errors.New("push endpoint must be an https URL")
	}
	if p := u.Port(); p != "" && p != "443" {
		return errors.New("push endpoint must use port 443")
	}
	host := strings.ToLower(u.Hostname())
	if net.ParseIP(host) != nil {
		return errors.New("push endpoint must not be an IP address")
	}
	if host == "fcm.googleapis.com" {
		return nil
	}
	for _, s := range pushHostSuffixes {
		if strings.HasSuffix(host, s) {
			return nil
		}
	}
	return errors.New("push endpoint is not a known push service")
}
