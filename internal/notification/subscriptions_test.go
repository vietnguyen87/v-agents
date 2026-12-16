package notification

import (
	"context"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// memSubs is an in-memory SubscriptionRepository for the Subscriptions rules; the SQL
// behaviour is tested on the sqlite repository.
type memSubs struct {
	rows    map[string]domain.PushSubscription // by id
	kept    map[string]int                     // token -> n passed to KeepNewest
	deleted []string
}

func newMemSubs() *memSubs {
	return &memSubs{rows: map[string]domain.PushSubscription{}, kept: map[string]int{}}
}

func (m *memSubs) ByEndpoint(_ context.Context, endpoint string) (domain.PushSubscription, bool, error) {
	for _, r := range m.rows {
		if r.Endpoint == endpoint {
			return r, true, nil
		}
	}
	return domain.PushSubscription{}, false, nil
}
func (m *memSubs) Save(_ context.Context, s domain.PushSubscription) error {
	m.rows[s.ID] = s
	return nil
}
func (m *memSubs) KeepNewest(_ context.Context, tokenID string, n int) error {
	m.kept[tokenID] = n
	return nil
}
func (m *memSubs) DeleteUnusable(context.Context, string) error { return nil }
func (m *memSubs) WithKey(_ context.Context, keyHash string) ([]domain.PushSubscription, error) {
	var out []domain.PushSubscription
	for _, r := range m.rows {
		if r.KeyHash == keyHash {
			out = append(out, r)
		}
	}
	return out, nil
}
func (m *memSubs) Owned(context.Context, string, string) (domain.PushSubscription, bool, error) {
	return domain.PushSubscription{}, false, nil
}
func (m *memSubs) DeleteOwned(context.Context, string, string) (bool, error) { return false, nil }
func (m *memSubs) Delete(_ context.Context, id string) error {
	m.deleted = append(m.deleted, id)
	delete(m.rows, id)
	return nil
}
func (m *memSubs) RecordSuccess(context.Context, string, time.Time) error       { return nil }
func (m *memSubs) RecordError(context.Context, string, string, time.Time) error { return nil }

// passTx runs fn directly: the rules need no real transaction.
type passTx struct{}

func (passTx) WithinTx(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }
func (passTx) AfterCommit(_ context.Context, fn func())                           { fn() }

func TestUpsertTakesOverEndpointWithACleanRecordAndCapsDevices(t *testing.T) {
	repo := newMemSubs()
	s := NewSubscriptions(repo, passTx{}, func() time.Time { return t0 })
	ctx := context.Background()
	ok := t0.Add(-time.Hour)
	repo.rows["old"] = domain.PushSubscription{ID: "old", TokenID: "a", Endpoint: "https://web.push.apple.com/x",
		KeyHash: "k0", LastSuccessAt: &ok, LastError: "x", LastErrorAt: &ok}
	if err := s.Upsert(ctx, "b", "https://web.push.apple.com/x", []byte{1, 2}, []byte{3}, "k1"); err != nil {
		t.Fatal(err)
	}
	r := repo.rows["old"]
	if len(repo.rows) != 1 || r.TokenID != "b" || r.KeyHash != "k1" || !r.CreatedAt.Equal(t0) ||
		r.LastSuccessAt != nil || r.LastError != "" || r.LastErrorAt != nil || r.P256dh != "AQI" || r.Auth != "Aw" {
		t.Fatalf("taken-over row %+v", r)
	}
	if repo.kept["b"] != maxSubsPerToken {
		t.Fatalf("cap not applied for the new owner: %v", repo.kept)
	}
	s.Upsert(ctx, "b", "https://web.push.apple.com/new", []byte{1}, []byte{1}, "k1")
	if len(repo.rows) != 2 {
		t.Fatal("a new endpoint did not get its own row")
	}
}

func TestActiveDecodesKeysAndDropsUnreadableRows(t *testing.T) {
	repo := newMemSubs()
	s := NewSubscriptions(repo, passTx{}, func() time.Time { return t0 })
	repo.rows["good"] = domain.PushSubscription{ID: "good", KeyHash: "k", P256dh: "AQI", Auth: "Aw"}
	repo.rows["bad"] = domain.PushSubscription{ID: "bad", KeyHash: "k", P256dh: "!!", Auth: "Aw"}
	subs, err := s.Active(context.Background(), "k")
	if err != nil || len(subs) != 1 || string(subs[0].P256dh) != "\x01\x02" || string(subs[0].Auth) != "\x03" {
		t.Fatalf("active %+v, err %v", subs, err)
	}
	if len(repo.deleted) != 1 || repo.deleted[0] != "bad" {
		t.Fatalf("deleted %v, want the unreadable row", repo.deleted)
	}
}
