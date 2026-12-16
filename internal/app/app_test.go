package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/config"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
)

// TestServeForwardsAttentionEventsToWebhook checks the wiring from configuration to a
// running daemon: an event published on the bus reaches the configured endpoint with
// the task's title.
func TestServeForwardsAttentionEventsToWebhook(t *testing.T) {
	var mu sync.Mutex
	var got []string
	rcv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Title, Text string }
		json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		got = append(got, b.Title+" | "+b.Text)
		mu.Unlock()
	}))
	defer rcv.Close()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfgPath, []byte(fmt.Sprintf("server: {port: %d}\nstorage: {data_dir: %s}\n", port, dir)), 0o600)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	// Set after Load: the file format only accepts https, the test receiver is plain http.
	cfg.Notifications.WebhookURL = rcv.URL

	a, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.Alerts == nil {
		t.Fatal("webhook_url is set but no forwarder was built")
	}
	now := time.Now().UTC()
	if err := sqlite.NewTaskRepo(a.DB).Insert(context.Background(), domain.Task{ID: "t1", Title: "Fix login", Status: domain.StatusCompleted, CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Serve(ctx) }()
	defer func() { cancel(); <-done }()

	a.Bus.Publish(context.Background(), event.Draft{Type: event.AgentCompleted, TaskID: "t1", Message: "ignored"})
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		mu.Lock()
		for _, g := range got {
			if g == "Fix login | Completed" {
				mu.Unlock()
				return
			}
		}
		mu.Unlock()
	}
	t.Fatalf("webhook did not receive the completion; got %v", got)
}

// TestWebPushWiring checks that enabling web push alone builds the sender and the alert
// loop, keeps the VAPID key across restarts, and prunes rows of revoked tokens at start.
func TestWebPushWiring(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfgPath, []byte(fmt.Sprintf("storage: {data_dir: %s}\nnotifications: {app_url: 'https://host.ts.net', web_push: {enabled: true}}\n", dir)), 0o600)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	a, err := New(cfg, log, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if a.WebPush == nil || a.Alerts == nil || a.PushSubs == nil {
		t.Fatalf("push=%v alerts=%v subs=%v", a.WebPush != nil, a.Alerts != nil, a.PushSubs != nil)
	}
	key := a.WebPush.PublicKey()
	now := time.Now().UTC()
	if err := sqlite.NewTokenRepo(a.DB).Insert(context.Background(), domain.ClientToken{ID: "gone", Name: "gone", TokenHash: "h", CreatedAt: now, RevokedAt: &now}); err != nil {
		t.Fatal(err)
	}
	if err := sqlite.NewPushSubscriptionRepo(a.DB).Save(context.Background(), domain.PushSubscription{ID: "s", TokenID: "gone", Endpoint: "https://web.push.apple.com/x",
		P256dh: "p", Auth: "a", KeyHash: a.WebPush.KeyHash(), CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	a.Close()

	b, err := New(cfg, log, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if b.WebPush.PublicKey() != key {
		t.Fatal("VAPID key changed across restarts")
	}
	var n int64
	b.DB.Table("push_subscriptions").Count(&n)
	if n != 0 {
		t.Fatal("subscription of a revoked token survived startup")
	}
}

// With Web Push disabled, a nil *WebPush must not reach api.Deps as a non-nil interface:
// the push info endpoint answers "disabled" instead of calling methods on nil.
func TestPushInfoWithPushDisabled(t *testing.T) {
	dir := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = dir
	cfg.Storage.DatabasePath = filepath.Join(dir, "data", "workspace.db")
	a, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if a.WebPush != nil {
		t.Fatal("web push is on by default")
	}
	_, secret, err := a.Tokens.Create(context.Background(), "phone")
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/push", nil)
	req.Host = "127.0.0.1"
	req.Header.Set("Authorization", "Bearer "+secret)
	w := httptest.NewRecorder()
	a.Handler.ServeHTTP(w, req)
	var body map[string]any
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &body) != nil || body["enabled"] != false {
		t.Fatalf("GET /push with push disabled: %d %s", w.Code, w.Body)
	}
}
