package webpush

import (
	"context"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/notification"
)

// fakeStore records what the sender did to each subscription.
type fakeStore struct {
	mu      sync.Mutex
	subs    []notification.Sub
	ok      map[string]int
	errs    map[string]string
	deleted map[string]bool
	asked   string // key hash passed to Active
}

func newFakeStore(subs ...notification.Sub) *fakeStore {
	return &fakeStore{subs: subs, ok: map[string]int{}, errs: map[string]string{}, deleted: map[string]bool{}}
}

func (f *fakeStore) Active(_ context.Context, keyHash string) ([]notification.Sub, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = keyHash
	return append([]notification.Sub(nil), f.subs...), nil
}
func (f *fakeStore) Delete(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.deleted[id] = true
	return nil
}
func (f *fakeStore) MarkSuccess(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ok[id]++
	return nil
}
func (f *fakeStore) MarkError(_ context.Context, id, msg string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.errs[id] = msg
	return nil
}

// device is a browser-side subscription key pair plus the push service stub it uses.
type device struct {
	priv *ecdh.PrivateKey
	auth []byte
	srv  *httptest.Server

	mu       sync.Mutex
	requests []*http.Request
	payloads []map[string]any
}

// newDevice answers with the queued responses (status, reason, Retry-After), then 201.
func newDevice(t *testing.T, answers ...[3]string) *device {
	t.Helper()
	d := &device{auth: make([]byte, 16)}
	d.priv, _ = ecdh.P256().GenerateKey(rand.Reader)
	rand.Read(d.auth)
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		d.mu.Lock()
		defer d.mu.Unlock()
		d.requests = append(d.requests, r)
		if len(answers) > 0 {
			a := answers[0]
			answers = answers[1:]
			if a[2] != "" {
				w.Header().Set("Retry-After", a[2])
			}
			if a[0] == "302" {
				w.Header().Set("Location", a[1])
				w.WriteHeader(http.StatusFound)
				return
			}
			code := map[string]int{"400": 400, "403": 403, "404": 404, "410": 410, "429": 429, "503": 503}[a[0]]
			w.WriteHeader(code)
			if a[1] != "" {
				json.NewEncoder(w).Encode(map[string]string{"reason": a[1]})
			}
			return
		}
		plain, err := decrypt(d.priv, d.auth, body)
		if err != nil {
			t.Errorf("device could not decrypt: %v", err)
		}
		var m map[string]any
		json.Unmarshal(plain, &m)
		d.payloads = append(d.payloads, m)
		w.WriteHeader(http.StatusCreated)
	}))
	t.Cleanup(d.srv.Close)
	return d
}

func (d *device) sub(id string) notification.Sub {
	return notification.Sub{ID: id, Endpoint: d.srv.URL + "/push/" + id, P256dh: d.priv.PublicKey().Bytes(), Auth: d.auth}
}

func (d *device) count() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.requests)
}

func newTestPush(t *testing.T, store SubStore) *WebPush {
	t.Helper()
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	w := New(key, "https://host.ts.net", false, store, func() int64 { return 3 }, quietLog())
	w.retryWaits = []time.Duration{time.Millisecond, time.Millisecond}
	return w
}

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

const taskUUID = "0f8fad5b-d9cb-469f-a165-70867728950e"

func TestDeliverSendsEncryptedAlertWithHints(t *testing.T) {
	dev := newDevice(t)
	store := newFakeStore(dev.sub("s1"))
	w := newTestPush(t, store)
	p := notification.Push{Title: "Fix login", Text: "Needs your approval to use Bash", EventType: event.AgentApproval,
		TaskID: taskUUID, URL: "https://host.ts.net/#tab=inbox&task=" + taskUUID, Excerpt: "secret reply"}
	if n := w.Deliver(context.Background(), p); n != 1 {
		t.Fatalf("delivered %d", n)
	}
	if store.asked != w.KeyHash() || store.ok["s1"] != 1 {
		t.Fatalf("store: asked=%q ok=%v", store.asked, store.ok)
	}
	r := dev.requests[0]
	if r.Header.Get("TTL") != "300" || r.Header.Get("Urgency") != "high" ||
		r.Header.Get("Topic") != strings.ReplaceAll(taskUUID, "-", "") ||
		r.Header.Get("Content-Encoding") != "aes128gcm" || r.Header.Get("Content-Type") != "application/octet-stream" ||
		!strings.HasPrefix(r.Header.Get("Authorization"), "vapid t=") {
		t.Fatalf("headers %v", r.Header)
	}
	m := dev.payloads[0]
	if m["title"] != "Fix login" || m["body"] != "Needs your approval to use Bash" || m["tag"] != taskUUID ||
		m["url"] != "/#tab=inbox&task="+taskUUID || m["badge"] != float64(3) {
		t.Fatalf("payload %v", m)
	}
}

func TestHintsByKind(t *testing.T) {
	cases := map[string][2]any{
		event.AgentPermission: {300, "high"}, event.AgentApproval: {300, "high"},
		event.AgentWaitingInput: {3600, "high"},
		event.AgentCompleted:    {21600, "normal"}, event.AgentFailed: {21600, "normal"}, event.WorktreeWarning: {21600, "normal"},
	}
	for kind, want := range cases {
		if ttl, urg := hintsFor(kind); ttl != want[0] || urg != want[1] {
			t.Errorf("%s: %d %s", kind, ttl, urg)
		}
	}
	if topicFor("t-1") != "" || topicFor(strings.ToUpper(taskUUID)) != "" || len(topicFor(taskUUID)) != 32 {
		t.Fatal("topic accepts a non-uuid id")
	}
}

func TestPayloadExcerptOnlyWhenEnabledAndCutToFit(t *testing.T) {
	w := newTestPush(t, newFakeStore())
	p := notification.Push{Title: "T", Text: "Waiting for your input", EventType: event.AgentWaitingInput, Excerpt: "the reply"}
	d, _ := w.prepare(p)
	if strings.Contains(string(d.payload), "the reply") {
		t.Fatal("excerpt sent while push excerpts are off")
	}
	w.includeExcerpt = true
	d, _ = w.prepare(p)
	var m pushMessage
	json.Unmarshal(d.payload, &m)
	if m.Body != "Waiting for your input\nthe reply" || m.URL != "/" || m.Tag != "agent-control" {
		t.Fatalf("payload %+v", m)
	}

	p.Excerpt = strings.Repeat("é<", 3000) // escapes grow in JSON
	d, err := w.prepare(p)
	json.Unmarshal(d.payload, &m)
	if err != nil || len(d.payload) > maxPayload || !strings.HasPrefix(m.Body, "Waiting for your input\né<") || m.Title != "T" {
		t.Fatalf("long excerpt: %d bytes, err %v", len(d.payload), err)
	}
	p.Excerpt, p.Title = "", strings.Repeat("x", 5000)
	d, err = w.prepare(p)
	json.Unmarshal(d.payload, &m)
	if err != nil || len(d.payload) > maxPayload || m.Body != "Waiting for your input" || len(m.Title) < 3000 {
		t.Fatalf("long title: %d bytes, err %v", len(d.payload), err)
	}
}

func TestStuckDeviceDoesNotDelayTheOthers(t *testing.T) {
	release := make(chan struct{})
	stuck := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer stuck.Close()
	defer close(release)
	fast := newDevice(t)
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	store := newFakeStore(notification.Sub{ID: "stuck", Endpoint: stuck.URL, P256dh: ua.PublicKey().Bytes(), Auth: make([]byte, 16)}, fast.sub("fast"))
	w := newTestPush(t, store)
	w.deadline = 300 * time.Millisecond

	start := time.Now()
	n := w.Deliver(context.Background(), notification.Push{Title: "T", Text: "Completed", EventType: event.AgentCompleted})
	if took := time.Since(start); took > time.Second {
		t.Fatalf("event took %v with a %v deadline", took, w.deadline)
	}
	if n != 1 || store.ok["fast"] != 1 || store.errs["stuck"] != "timed out" {
		t.Fatalf("delivered=%d ok=%v errs=%v", n, store.ok, store.errs)
	}
}

func TestResultClassification(t *testing.T) {
	cases := []struct {
		name    string
		answers [][3]string
		deleted bool
		err     string // stored error, "" when none
		calls   int
	}{
		{"gone", [][3]string{{"410", "", ""}}, true, "", 1},
		{"not found", [][3]string{{"404", "", ""}}, true, "", 1},
		{"key changed", [][3]string{{"400", "VapidPkHashMismatch", ""}}, true, "", 1},
		{"transient then ok", [][3]string{{"503", "", ""}, {"429", "TooManyRequests", ""}}, false, "", 3},
		{"rejected jwt", [][3]string{{"403", "BadJwtToken", ""}}, false, "push service answered HTTP 403 BadJwtToken", 1},
		{"other 400 kept", [][3]string{{"400", "BadWebPushTopic", ""}}, false, "push service answered HTTP 400 BadWebPushTopic", 1},
		{"retries exhausted", [][3]string{{"503", "", ""}, {"503", "", ""}, {"503", "", ""}}, false, "push service answered HTTP 503", 3},
		{"retry-after beyond deadline", [][3]string{{"429", "", "60"}}, false, "push service answered HTTP 429", 1},
		{"retry-after within deadline", [][3]string{{"429", "", "1"}}, false, "", 2},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dev := newDevice(t, c.answers...)
			store := newFakeStore(dev.sub("s"))
			w := newTestPush(t, store)
			w.deadline = 3 * time.Second
			n := w.Deliver(context.Background(), notification.Push{Title: "T", Text: "Completed", EventType: event.AgentCompleted})
			if store.deleted["s"] != c.deleted || store.errs["s"] != c.err || dev.count() != c.calls {
				t.Fatalf("deleted=%v err=%q calls=%d", store.deleted["s"], store.errs["s"], dev.count())
			}
			if wantOK := !c.deleted && c.err == ""; (n == 1) != wantOK {
				t.Fatalf("delivered %d", n)
			}
		})
	}
}

func TestRedirectIsNotFollowedAndEndpointNeverInErrors(t *testing.T) {
	target := newDevice(t)
	dev := newDevice(t, [3]string{"302", target.srv.URL, ""})
	store := newFakeStore(dev.sub("s"))
	w := newTestPush(t, store)
	if n := w.Deliver(context.Background(), notification.Push{Title: "T", Text: "Completed"}); n != 0 || target.count() != 0 {
		t.Fatalf("redirect followed: delivered=%d target calls=%d", n, target.count())
	}
	if store.errs["s"] != "push service answered HTTP 302" {
		t.Fatalf("err %q", store.errs["s"])
	}

	gone := newDevice(t)
	sub := gone.sub("SECRETPATH")
	gone.srv.Close() // connection refused
	store = newFakeStore(sub)
	w = newTestPush(t, store)
	w.Deliver(context.Background(), notification.Push{Title: "T", Text: "Completed"})
	// The path is the capability; the push service host may appear (as in a dial error).
	if msg := store.errs["SECRETPATH"]; msg == "" || strings.Contains(msg, "/push/") || strings.Contains(msg, "SECRETPATH") {
		t.Fatalf("error reveals the endpoint: %q", msg)
	}
}

func TestAllowedEndpoint(t *testing.T) {
	ok := []string{
		"https://web.push.apple.com/QGxyz", "https://web.push.apple.com:443/x",
		"https://fcm.googleapis.com/fcm/send/abc", "https://updates.push.services.mozilla.com/wpush/v2/x",
		"https://wns2-par02p.notify.windows.com/w/?token=x",
	}
	bad := []string{
		"http://web.push.apple.com/x", "https://web.push.apple.com:8443/x", "https://evil.com/x",
		"https://push.apple.com.evil.com/x", "https://evilpush.apple.com/x", "https://xfcm.googleapis.com/x",
		"https://1.2.3.4/x", "https://[::1]/x", "https://user:pw@web.push.apple.com/x", "not a url", "",
	}
	for _, u := range ok {
		if err := AllowedEndpoint(u); err != nil {
			t.Errorf("%s rejected: %v", u, err)
		}
	}
	for _, u := range bad {
		if AllowedEndpoint(u) == nil {
			t.Errorf("%s accepted", u)
		}
	}
}

func TestAudienceIsTheOrigin(t *testing.T) {
	for raw, want := range map[string]string{
		"https://web.push.apple.com/x":          "https://web.push.apple.com",
		"https://Web.Push.Apple.com:443/x":      "https://web.push.apple.com",
		"https://fcm.googleapis.com/fcm/send/a": "https://fcm.googleapis.com",
		"http://127.0.0.1:8080/push/s":          "http://127.0.0.1:8080",
	} {
		u, _ := url.Parse(raw)
		if got := audience(u); got != want {
			t.Errorf("%s: aud %q, want %q", raw, got, want)
		}
	}
}

func TestShutdownDoesNotRecordADeviceError(t *testing.T) {
	release := make(chan struct{})
	stuck := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-release }))
	defer stuck.Close()
	defer close(release)
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	store := newFakeStore(notification.Sub{ID: "s", Endpoint: stuck.URL, P256dh: ua.PublicKey().Bytes(), Auth: make([]byte, 16)})
	w := newTestPush(t, store)
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel) // hostd stopping mid-send
	if n := w.Deliver(ctx, notification.Push{Title: "T", Text: "Completed"}); n != 0 {
		t.Fatalf("delivered %d", n)
	}
	if msg, has := store.errs["s"]; has {
		t.Fatalf("shutdown recorded a device error: %q", msg)
	}
}

func TestPushTestSendsOnceWithoutRetry(t *testing.T) {
	dev := newDevice(t, [3]string{"503", "", ""})
	store := newFakeStore()
	w := newTestPush(t, store)
	err := w.Test(context.Background(), dev.sub("s"))
	if err == nil || err.Error() != "push service answered HTTP 503" || dev.count() != 1 || store.errs["s"] == "" {
		t.Fatalf("err=%v calls=%d stored=%q", err, dev.count(), store.errs["s"])
	}
	if err := w.Test(context.Background(), dev.sub("s")); err != nil || store.ok["s"] != 1 {
		t.Fatalf("second test: %v", err)
	}
	if r := dev.requests[1]; r.Header.Get("TTL") != "300" || r.Header.Get("Urgency") != "high" {
		t.Fatalf("test hints: %v", r.Header)
	}
	if m := dev.payloads[0]; m["url"] != "/" || m["body"] != "Test notification: alerts on this phone work" {
		t.Fatalf("payload %v", m)
	}
}

func TestSendReportsWhetherADeviceWasReached(t *testing.T) {
	if reached, err := newTestPush(t, newFakeStore()).Send(context.Background(), notification.Push{Title: "T", Text: "x"}); reached || err != nil {
		t.Fatalf("no device: reached %v, err %v", reached, err)
	}
	dev := newDevice(t)
	if reached, _ := newTestPush(t, newFakeStore(dev.sub("s"))).Send(context.Background(), notification.Push{Title: "T", Text: "x"}); !reached {
		t.Fatal("device accepted but Send reported not reached")
	}
}

// A quiet task is pushed like a task waiting for input.
func TestHintsForStalledTask(t *testing.T) {
	if ttl, urg := hintsFor(event.AgentStalled); ttl != 3600 || urg != "high" {
		t.Errorf("%d %s", ttl, urg)
	}
}
