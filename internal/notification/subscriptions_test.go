package notification

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/gorm"

	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/storage/sqlite"
)

func newSubDB(t *testing.T, tokens ...string) (*gorm.DB, *SubscriptionStore) {
	t.Helper()
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range tokens {
		db.Create(&storage.ClientToken{ID: id, Name: id, TokenHash: "h-" + id, CreatedAt: time.Now().UTC()})
	}
	return db, NewSubscriptionStore(db)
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
	db, s := newSubDB(t, "a", "b")
	p, auth := testKeys()
	s.Upsert("a", "https://web.push.apple.com/a", p, auth, "key1")
	s.Upsert("b", "https://web.push.apple.com/b", p, auth, "key1")
	s.Upsert("a", "https://web.push.apple.com/old", p, auth, "key0")

	subs, err := s.Active("key1")
	if err != nil || len(subs) != 2 || countSubs(db) != 2 {
		t.Fatalf("active=%d rows=%d err=%v", len(subs), countSubs(db), err)
	}
	if string(subs[0].P256dh) != string(p) || string(subs[0].Auth) != string(auth) {
		t.Fatal("keys not decoded")
	}

	db.Model(&storage.ClientToken{}).Where("id = ?", "b").Update("revoked_at", time.Now().UTC())
	subs, _ = s.Active("key1")
	if len(subs) != 1 || subs[0].Endpoint != "https://web.push.apple.com/a" || countSubs(db) != 1 {
		t.Fatalf("after revoke: active=%v rows=%d", subs, countSubs(db))
	}
}

func TestUpsertCapsDevicesPerTokenAndTakesOverEndpoints(t *testing.T) {
	db, s := newSubDB(t, "a", "b")
	p, auth := testKeys()
	for i := range maxSubsPerToken {
		s.Upsert("a", fmt.Sprintf("https://web.push.apple.com/%d", i), p, auth, "k")
		db.Model(&storage.PushSubscription{}).Where("endpoint = ?", fmt.Sprintf("https://web.push.apple.com/%d", i)).
			Update("created_at", time.Date(2026, 1, 1, 0, i, 0, 0, time.UTC))
	}
	s.Upsert("a", "https://web.push.apple.com/new1", p, auth, "k")
	s.Upsert("a", "https://web.push.apple.com/new2", p, auth, "k")
	if n := countSubs(db); n != maxSubsPerToken {
		t.Fatalf("rows = %d, want %d", n, maxSubsPerToken)
	}
	for _, gone := range []string{"0", "1"} {
		if _, ok, _ := s.Owned("a", "https://web.push.apple.com/"+gone); ok {
			t.Fatalf("oldest device %s kept", gone)
		}
	}

	// The same phone registered from another token now belongs to that token.
	s.Upsert("b", "https://web.push.apple.com/new1", p, auth, "k")
	if _, ok, _ := s.Owned("a", "https://web.push.apple.com/new1"); ok {
		t.Fatal("endpoint still owned by the old token")
	}
	if _, ok, _ := s.Owned("b", "https://web.push.apple.com/new1"); !ok {
		t.Fatal("endpoint not owned by the new token")
	}
}

func TestOwnershipAndDeliveryResults(t *testing.T) {
	_, s := newSubDB(t, "a", "b")
	p, auth := testKeys()
	s.Upsert("a", "https://web.push.apple.com/a", p, auth, "k")
	if ok, _ := s.DeleteOwned("b", "https://web.push.apple.com/a"); ok {
		t.Fatal("token b deleted token a's device")
	}
	row, ok, _ := s.Owned("a", "https://web.push.apple.com/a")
	if !ok {
		t.Fatal("row missing")
	}
	s.MarkError(row.ID, "push service answered HTTP 403 BadJwtToken")
	row, _, _ = s.Owned("a", "https://web.push.apple.com/a")
	if row.LastError != "push service answered HTTP 403 BadJwtToken" || row.LastErrorAt == nil {
		t.Fatalf("error not recorded: %+v", row)
	}
	s.MarkSuccess(row.ID)
	row, _, _ = s.Owned("a", "https://web.push.apple.com/a")
	if row.LastError != "" || row.LastErrorAt != nil || row.LastSuccessAt == nil {
		t.Fatalf("success not recorded: %+v", row)
	}
	if ok, _ := s.DeleteOwned("a", "https://web.push.apple.com/a"); !ok {
		t.Fatal("owner could not delete")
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

func TestReRegistrationStartsWithACleanRecord(t *testing.T) {
	_, s := newSubDB(t, "a", "b")
	p, auth := testKeys()
	s.Upsert("a", "https://web.push.apple.com/a", p, auth, "k")
	row, _, _ := s.Owned("a", "https://web.push.apple.com/a")
	s.MarkSuccess(row.ID)
	s.Upsert("b", "https://web.push.apple.com/a", p, auth, "k")
	row, _, _ = s.Owned("b", "https://web.push.apple.com/a")
	if row.LastSuccessAt != nil {
		t.Fatal("new owner inherits the previous owner's delivery")
	}
}

func TestActiveDropsUnreadableRowsAndDeleteRemovesDeadOnes(t *testing.T) {
	db, s := newSubDB(t, "a")
	p, auth := testKeys()
	s.Upsert("a", "https://web.push.apple.com/good", p, auth, "k")
	s.Upsert("a", "https://web.push.apple.com/bad", p, auth, "k")
	db.Model(&storage.PushSubscription{}).Where("endpoint = ?", "https://web.push.apple.com/bad").Update("p256dh", "!!not base64!!")

	subs, err := s.Active("k")
	if err != nil || len(subs) != 1 || subs[0].Endpoint != "https://web.push.apple.com/good" || countSubs(db) != 1 {
		t.Fatalf("active=%v rows=%d err=%v", subs, countSubs(db), err)
	}
	// The sender's cleanup for 404/410 against the real table.
	if err := s.Delete(subs[0].ID); err != nil || countSubs(db) != 0 {
		t.Fatalf("delete: rows=%d err=%v", countSubs(db), err)
	}
}
