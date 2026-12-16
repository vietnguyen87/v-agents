package sqlite

import (
	"context"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/security"
)

var (
	_ security.TokenRepository = (*TokenRepo)(nil)
	_ security.AuditRepository = (*AuditRepo)(nil)
)

// The token store keeps only the hash in client_tokens, and revoked or rotated tokens
// stop verifying.
func TestTokenRepoWithTokenStore(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	s := security.NewTokenStore(NewTokenRepo(db), domain.SystemClock, 3, time.Minute)
	rec, secret, err := s.Create(ctx, "phone")
	if err != nil {
		t.Fatal(err)
	}
	var stored string
	db.Raw("SELECT token_hash FROM client_tokens WHERE id = ?", rec.ID).Scan(&stored)
	if stored != security.HashSecret(secret) {
		t.Fatalf("stored %q, want the secret's hash", stored)
	}
	got, err := s.Verify(ctx, secret, "a")
	if err != nil || got.ID != rec.ID {
		t.Fatalf("Verify = %+v, %v", got, err)
	}
	var lastUsed *time.Time
	db.Raw("SELECT last_used_at FROM client_tokens WHERE id = ?", rec.ID).Scan(&lastUsed)
	if lastUsed == nil {
		t.Fatal("last_used_at not written")
	}
	rotated, newSecret, err := s.Rotate(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(ctx, secret, "a"); err == nil {
		t.Fatal("rotated-out token still accepted")
	}
	if n := s.Count(ctx); n != 1 {
		t.Fatalf("active tokens = %d, want 1", n)
	}
	if err := s.Revoke(ctx, rotated.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Revoke(ctx, rotated.ID); err == nil {
		t.Fatal("second revoke must fail")
	}
	if _, err := s.Verify(ctx, newSecret, "a"); err == nil {
		t.Fatal("revoked token accepted")
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 2 || list[0].ID != rec.ID || list[0].RevokedAt == nil {
		t.Fatalf("List = %+v, %v; want both tokens, oldest first, revoked", list, err)
	}
}

// On the real database, a cancelled request still verifies a valid token and writes no
// failure audit; the audit entry of a cancelled request is still stored.
func TestCancelledRequestsOnRealDatabase(t *testing.T) {
	db, _ := openTx(t)
	s := security.NewTokenStore(NewTokenRepo(db), domain.SystemClock, 1, time.Minute)
	_, secret, _ := s.Create(context.Background(), "phone")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Verify(ctx, secret, "a"); err != nil {
		t.Fatalf("valid token on a cancelled request: %v", err)
	}
	a := security.NewAuditor(NewAuditRepo(db), domain.SystemClock, quietLog())
	a.Record(ctx, "phone", "approval.approve", "id", "")
	if got, _ := a.Recent(context.Background(), 10); len(got) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(got))
	}
}

func TestTokenRepoActiveMissing(t *testing.T) {
	db, _ := openTx(t)
	r := NewTokenRepo(db)
	if _, ok, err := r.ActiveByHash(context.Background(), "nope"); ok || err != nil {
		t.Fatalf("missing hash: ok=%v err=%v", ok, err)
	}
	if _, ok, err := r.ActiveByID(context.Background(), "nope"); ok || err != nil {
		t.Fatalf("missing id: ok=%v err=%v", ok, err)
	}
}

// Recent returns the newest entries first, at most limit.
func TestAuditRepoRecent(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	a := security.NewAuditor(NewAuditRepo(db), domain.SystemClock, quietLog())
	for _, action := range []string{"one", "two", "three"} {
		a.Record(ctx, "test", action, "", "")
	}
	got, err := a.Recent(ctx, 2)
	if err != nil || len(got) != 2 || got[0].Action != "three" || got[1].Action != "two" {
		t.Fatalf("Recent(2) = %+v, %v", got, err)
	}
}
