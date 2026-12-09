package sqlite

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"fmt"
	"testing"
	"time"

	"gorm.io/gorm"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/notification"
	"personal-ai-workspace/internal/storage"
)

var _ notification.SubscriptionRepository = (*PushSubscriptionRepo)(nil)

// maxSubsPerToken mirrors the cap the notification rules apply.
const maxSubsPerToken = 10

// newSubDB returns the Subscriptions rules on a fresh database with the given tokens.
func newSubDB(t *testing.T, tokens ...string) (*gorm.DB, *notification.Subscriptions) {
	t.Helper()
	db, tx := openTx(t)
	for _, id := range tokens {
		db.Create(&storage.ClientToken{ID: id, Name: id, TokenHash: "h-" + id, CreatedAt: time.Now().UTC()})
	}
	return db, notification.NewSubscriptions(NewPushSubscriptionRepo(db), tx, domain.SystemClock)
}

func testKeys() ([]byte, []byte) {
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	return k.PublicKey().Bytes(), auth
}

func countSubs(db *gorm.DB) int64 {
	var n int64
	db.Model(&storage.PushSubscription{}).Count(&n)
	return n
}

func TestActivePrunesRevokedTokensAndOtherKeys(t *testing.T) {
	ctx := context.Background()
	db, s := newSubDB(t, "a", "b")
	p, auth := testKeys()
	s.Upsert(ctx, "a", "https://web.push.apple.com/a", p, auth, "key1")
	s.Upsert(ctx, "b", "https://web.push.apple.com/b", p, auth, "key1")
	s.Upsert(ctx, "a", "https://web.push.apple.com/old", p, auth, "key0")

	subs, err := s.Active(ctx, "key1")
	if err != nil || len(subs) != 2 || countSubs(db) != 2 {
		t.Fatalf("active=%d rows=%d err=%v", len(subs), countSubs(db), err)
	}
	if string(subs[0].P256dh) != string(p) || string(subs[0].Auth) != string(auth) {
		t.Fatal("keys not decoded")
	}

	db.Model(&storage.ClientToken{}).Where("id = ?", "b").Update("revoked_at", time.Now().UTC())
	subs, _ = s.Active(ctx, "key1")
	if len(subs) != 1 || subs[0].Endpoint != "https://web.push.apple.com/a" || countSubs(db) != 1 {
		t.Fatalf("after revoke: active=%v rows=%d", subs, countSubs(db))
	}
}

func TestUpsertCapsDevicesPerTokenAndTakesOverEndpoints(t *testing.T) {
	ctx := context.Background()
	db, s := newSubDB(t, "a", "b")
	p, auth := testKeys()
	for i := range maxSubsPerToken {
		s.Upsert(ctx, "a", fmt.Sprintf("https://web.push.apple.com/%d", i), p, auth, "k")
		db.Model(&storage.PushSubscription{}).Where("endpoint = ?", fmt.Sprintf("https://web.push.apple.com/%d", i)).
			Update("created_at", time.Date(2026, 1, 1, 0, i, 0, 0, time.UTC))
	}
	s.Upsert(ctx, "a", "https://web.push.apple.com/new1", p, auth, "k")
	s.Upsert(ctx, "a", "https://web.push.apple.com/new2", p, auth, "k")
	if n := countSubs(db); n != maxSubsPerToken {
		t.Fatalf("rows = %d, want %d", n, maxSubsPerToken)
	}
	for _, gone := range []string{"0", "1"} {
		if _, ok, _ := s.Owned(ctx, "a", "https://web.push.apple.com/"+gone); ok {
			t.Fatalf("oldest device %s kept", gone)
		}
	}

	// The same phone registered from another token now belongs to that token.
	s.Upsert(ctx, "b", "https://web.push.apple.com/new1", p, auth, "k")
	if _, ok, _ := s.Owned(ctx, "a", "https://web.push.apple.com/new1"); ok {
		t.Fatal("endpoint still owned by the old token")
	}
	if _, ok, _ := s.Owned(ctx, "b", "https://web.push.apple.com/new1"); !ok {
		t.Fatal("endpoint not owned by the new token")
	}
}

func TestOwnershipAndDeliveryResults(t *testing.T) {
	ctx := context.Background()
	_, s := newSubDB(t, "a", "b")
	p, auth := testKeys()
	s.Upsert(ctx, "a", "https://web.push.apple.com/a", p, auth, "k")
	if ok, _ := s.DeleteOwned(ctx, "b", "https://web.push.apple.com/a"); ok {
		t.Fatal("token b deleted token a's device")
	}
	row, ok, _ := s.Owned(ctx, "a", "https://web.push.apple.com/a")
	if !ok {
		t.Fatal("row missing")
	}
	s.MarkError(ctx, row.ID, "push service answered HTTP 403 BadJwtToken")
	row, _, _ = s.Owned(ctx, "a", "https://web.push.apple.com/a")
	if row.LastError != "push service answered HTTP 403 BadJwtToken" || row.LastErrorAt == nil {
		t.Fatalf("error not recorded: %+v", row)
	}
	s.MarkSuccess(ctx, row.ID)
	row, _, _ = s.Owned(ctx, "a", "https://web.push.apple.com/a")
	if row.LastError != "" || row.LastErrorAt != nil || row.LastSuccessAt == nil {
		t.Fatalf("success not recorded: %+v", row)
	}
	if ok, _ := s.DeleteOwned(ctx, "a", "https://web.push.apple.com/a"); !ok {
		t.Fatal("owner could not delete")
	}
}

func TestReRegistrationStartsWithACleanRecord(t *testing.T) {
	ctx := context.Background()
	_, s := newSubDB(t, "a", "b")
	p, auth := testKeys()
	s.Upsert(ctx, "a", "https://web.push.apple.com/a", p, auth, "k")
	row, _, _ := s.Owned(ctx, "a", "https://web.push.apple.com/a")
	s.MarkSuccess(ctx, row.ID)
	s.Upsert(ctx, "b", "https://web.push.apple.com/a", p, auth, "k")
	row, _, _ = s.Owned(ctx, "b", "https://web.push.apple.com/a")
	if row.LastSuccessAt != nil {
		t.Fatal("new owner inherits the previous owner's delivery")
	}
}

func TestActiveDropsUnreadableRowsAndDeleteRemovesDeadOnes(t *testing.T) {
	ctx := context.Background()
	db, s := newSubDB(t, "a")
	p, auth := testKeys()
	s.Upsert(ctx, "a", "https://web.push.apple.com/good", p, auth, "k")
	s.Upsert(ctx, "a", "https://web.push.apple.com/bad", p, auth, "k")
	db.Model(&storage.PushSubscription{}).Where("endpoint = ?", "https://web.push.apple.com/bad").Update("p256dh", "!!not base64!!")

	subs, err := s.Active(ctx, "k")
	if err != nil || len(subs) != 1 || subs[0].Endpoint != "https://web.push.apple.com/good" || countSubs(db) != 1 {
		t.Fatalf("active=%v rows=%d err=%v", subs, countSubs(db), err)
	}
	// The sender's cleanup for 404/410 against the real table.
	if err := s.Delete(ctx, subs[0].ID); err != nil || countSubs(db) != 0 {
		t.Fatalf("delete: rows=%d err=%v", countSubs(db), err)
	}
}

func TestVAPIDKeyRepoInsertsOnce(t *testing.T) {
	db, _ := openTx(t)
	r := NewVAPIDKeyRepo(db)
	ctx := context.Background()
	if v, err := r.Get(ctx); v != "" || err != nil {
		t.Fatalf("empty store: %q, %v", v, err)
	}
	if err := r.InsertIfAbsent(ctx, "first"); err != nil {
		t.Fatal(err)
	}
	if err := r.InsertIfAbsent(ctx, "second"); err != nil {
		t.Fatal(err)
	}
	if v, _ := r.Get(ctx); v != "first" {
		t.Fatalf("stored %q, want the first key", v)
	}
}
