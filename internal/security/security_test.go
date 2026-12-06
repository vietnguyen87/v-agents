package security

import (
	"bytes"
	"errors"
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

// A locked-out address keeps working with a valid token: behind tailscale serve the phone
// shares 127.0.0.1 with every local process, so bad tokens from one of them must not lock
// the phone out. Only the first failure of a window and the lockout are audited.
func TestLockoutNeverBlocksAValidToken(t *testing.T) {
	db, _ := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	s := NewTokenStore(db, 3, time.Minute)
	_, secret, _ := s.Create("x")
	var actions []string
	for _, bad := range []string{"pat_bad", "pat_bad", "pat_bad", "pat_bad", "garbage"} {
		_, err := s.Verify(bad, "127.0.0.1")
		var ae *AuthError
		if !errors.As(err, &ae) {
			t.Fatalf("bad token: %v", err)
		}
		actions = append(actions, ae.Action)
	}
	if got := strings.Join(actions, ","); got != "auth.failed,,auth.locked_out,," {
		t.Fatalf("audit actions = %q", got)
	}
	if _, err := s.Verify("pat_bad", "127.0.0.1"); !errors.Is(err, ErrLockedOut) {
		t.Fatalf("bad token while locked: %v, want ErrLockedOut", err)
	}
	if _, err := s.Verify("garbage", "127.0.0.1"); !errors.Is(err, ErrLockedOut) {
		t.Fatalf("malformed token while locked: %v, want ErrLockedOut", err)
	}
	if _, err := s.Verify(secret, "127.0.0.1"); err != nil {
		t.Fatalf("valid token refused while the address is locked: %v", err)
	}
	if _, err := s.Verify("pat_bad", "5.6.7.8"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("other address: %v, want ErrUnauthorized", err)
	}
}

// The failure count restarts after a window of one lockout period without a lockout.
func TestFailureWindowRestarts(t *testing.T) {
	db, _ := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	s := NewTokenStore(db, 3, 50*time.Millisecond)
	s.Verify("pat_bad", "a")
	s.Verify("pat_bad", "a")
	time.Sleep(80 * time.Millisecond)
	_, err := s.Verify("pat_bad", "a")
	var ae *AuthError
	if !errors.As(err, &ae) || ae.Action != "auth.failed" {
		t.Fatalf("first failure of a new window: %+v", err)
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
