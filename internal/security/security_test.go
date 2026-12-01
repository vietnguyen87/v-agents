package security

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-ai-workspace/internal/storage/sqlite"
)

func TestTokenLifecycle(t *testing.T) {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	s := NewTokenStore(db, 3, time.Minute)
	rec, secret, err := s.Create("phone")
	if err != nil {
		t.Fatal(err)
	}
	var stored string
	db.Raw("SELECT token_hash FROM client_tokens WHERE id = ?", rec.ID).Scan(&stored)
	if strings.Contains(stored, secret) || stored == secret {
		t.Fatal("plaintext token stored")
	}
	if _, err := s.Verify(secret, "a"); err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
	rotated, newSecret, err := s.Rotate(rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(secret, "a"); err == nil {
		t.Fatal("rotated-out token still accepted")
	}
	if _, err := s.Verify(newSecret, "a"); err != nil {
		t.Fatal("new token rejected")
	}
	if err := s.Revoke(rotated.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(newSecret, "a"); err == nil {
		t.Fatal("revoked token accepted")
	}
}

func TestLockoutAfterFailures(t *testing.T) {
	db, _ := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	s := NewTokenStore(db, 3, time.Minute)
	_, secret, _ := s.Create("x")
	for i := 0; i < 3; i++ {
		s.Verify("pat_bad", "1.2.3.4")
	}
	if _, err := s.Verify(secret, "1.2.3.4"); err == nil || err == ErrUnauthorized {
		t.Fatalf("expected lockout, got %v", err)
	}
	if _, err := s.Verify(secret, "5.6.7.8"); err != nil {
		t.Fatal("other clients must not be locked out")
	}
}

func TestRedaction(t *testing.T) {
	in := "auth Bearer abcdefghijklmnop token pat_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAA key sk-ant-abcdefghijklmnopqrstuv"
	out := Redact(in)
	for _, leak := range []string{"abcdefghijklmnop", "pat_AAAA", "sk-ant"} {
		if strings.Contains(out, leak) {
			t.Fatalf("leaked %q in %q", leak, out)
		}
	}
	var buf bytes.Buffer
	log := slog.New(NewRedactingHandler(slog.NewTextHandler(&buf, nil)))
	log.Info("login pat_BBBBBBBBBBBBBBBBBBBBBBBBBBBB", "token", "anything", "note", "Bearer zzzzzzzzzzzz")
	if strings.Contains(buf.String(), "BBBB") || strings.Contains(buf.String(), "anything") || strings.Contains(buf.String(), "zzzz") {
		t.Fatalf("log leaked a secret: %s", buf.String())
	}
}

func TestPathGuard(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	repo := filepath.Join(root, "repo")
	os.MkdirAll(repo, 0o700)
	os.Symlink(outside, filepath.Join(root, "escape"))
	g := NewPathGuard([]string{root})
	if _, err := g.Check(repo); err != nil {
		t.Fatalf("repo inside root rejected: %v", err)
	}
	for _, bad := range []string{outside, filepath.Join(root, "escape"), filepath.Join(repo, "..", ".."), root + "-sibling", ""} {
		if _, err := g.Check(bad); err == nil {
			t.Fatalf("path %q should be rejected", bad)
		}
	}
	if _, err := NewPathGuard(nil).Check(repo); err == nil {
		t.Fatal("empty guard must reject everything")
	}
}
