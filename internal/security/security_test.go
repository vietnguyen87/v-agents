package security

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// memTokens is an in-memory TokenRepository.
type memTokens struct {
	mu   sync.Mutex
	rows []domain.ClientToken
}

func (m *memTokens) Insert(_ context.Context, t domain.ClientToken) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.rows = append(m.rows, t)
	return nil
}

func (m *memTokens) CountActive(context.Context) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var n int64
	for _, t := range m.rows {
		if t.RevokedAt == nil {
			n++
		}
	}
	return n, nil
}

func (m *memTokens) List(context.Context) ([]domain.ClientToken, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]domain.ClientToken(nil), m.rows...), nil
}

func (m *memTokens) find(match func(domain.ClientToken) bool) (domain.ClientToken, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, t := range m.rows {
		if t.RevokedAt == nil && match(t) {
			return t, true, nil
		}
	}
	return domain.ClientToken{}, false, nil
}

func (m *memTokens) ActiveByID(_ context.Context, id string) (domain.ClientToken, bool, error) {
	return m.find(func(t domain.ClientToken) bool { return t.ID == id })
}

// ActiveByHash fails on a cancelled ctx, as the database does.
func (m *memTokens) ActiveByHash(ctx context.Context, h string) (domain.ClientToken, bool, error) {
	if err := ctx.Err(); err != nil {
		return domain.ClientToken{}, false, err
	}
	return m.find(func(t domain.ClientToken) bool { return t.TokenHash == h })
}

func (m *memTokens) update(id string, f func(*domain.ClientToken) bool) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.rows {
		if m.rows[i].ID == id {
			return f(&m.rows[i])
		}
	}
	return false
}

func (m *memTokens) Revoke(_ context.Context, id string, at time.Time) (bool, error) {
	return m.update(id, func(t *domain.ClientToken) bool {
		if t.RevokedAt != nil {
			return false
		}
		t.RevokedAt = &at
		return true
	}), nil
}

func (m *memTokens) TouchLastUsed(_ context.Context, id string, at time.Time) error {
	m.update(id, func(t *domain.ClientToken) bool { t.LastUsedAt = &at; return true })
	return nil
}

// fakeClock is a settable domain.Clock.
type fakeClock struct{ t time.Time }

func (c *fakeClock) now() time.Time          { return c.t }
func (c *fakeClock) advance(d time.Duration) { c.t = c.t.Add(d) }

func newClock() *fakeClock { return &fakeClock{t: time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)} }

func TestTokenLifecycle(t *testing.T) {
	ctx := context.Background()
	repo := &memTokens{}
	s := NewTokenStore(repo, newClock().now, 3, time.Minute)
	rec, secret, err := s.Create(ctx, "phone")
	if err != nil {
		t.Fatal(err)
	}
	if stored := repo.rows[0].TokenHash; strings.Contains(stored, secret) || stored != HashSecret(secret) {
		t.Fatal("the store must keep only the hash of the secret")
	}
	if _, err := s.Verify(ctx, secret, "a"); err != nil {
		t.Fatalf("valid token rejected: %v", err)
	}
	rotated, newSecret, err := s.Rotate(ctx, rec.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.Name != "phone" {
		t.Errorf("rotated token name = %q, want the old name", rotated.Name)
	}
	if _, err := s.Verify(ctx, secret, "a"); err == nil {
		t.Fatal("rotated-out token still accepted")
	}
	if _, err := s.Verify(ctx, newSecret, "a"); err != nil {
		t.Fatal("new token rejected")
	}
	if err := s.Revoke(ctx, rotated.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Verify(ctx, newSecret, "a"); err == nil {
		t.Fatal("revoked token accepted")
	}
	if err := s.Revoke(ctx, rotated.ID); err == nil {
		t.Fatal("revoking twice must fail")
	}
	if _, _, err := s.Rotate(ctx, rotated.ID); err == nil {
		t.Fatal("rotating a revoked token must fail")
	}
	if n := s.Count(ctx); n != 0 {
		t.Fatalf("active tokens = %d, want 0", n)
	}
}

func TestCreateRejectsBadNames(t *testing.T) {
	s := NewTokenStore(&memTokens{}, newClock().now, 3, time.Minute)
	for _, name := range []string{"", "   ", strings.Repeat("x", 65)} {
		if _, _, err := s.Create(context.Background(), name); err == nil {
			t.Errorf("name %q accepted", name)
		}
	}
}

// Last use is written at most once a minute, so every request does not cost a write.
func TestVerifyTouchesLastUsedOncePerMinute(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	repo := &memTokens{}
	s := NewTokenStore(repo, clock.now, 3, time.Minute)
	_, secret, _ := s.Create(ctx, "phone")
	first := clock.t
	s.Verify(ctx, secret, "a")
	clock.advance(30 * time.Second)
	s.Verify(ctx, secret, "a")
	if got := *repo.rows[0].LastUsedAt; !got.Equal(first) {
		t.Fatalf("last used moved within a minute: %v", got)
	}
	clock.advance(31 * time.Second)
	s.Verify(ctx, secret, "a")
	if got := *repo.rows[0].LastUsedAt; !got.Equal(clock.t) {
		t.Fatalf("last used = %v, want %v", got, clock.t)
	}
}

// A locked-out address keeps working with a valid token: behind tailscale serve the phone
// shares 127.0.0.1 with every local process, so bad tokens from one of them must not lock
// the phone out. Only the first failure of a window and the lockout are audited.
func TestLockoutNeverBlocksAValidToken(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	s := NewTokenStore(&memTokens{}, clock.now, 3, time.Minute)
	_, secret, _ := s.Create(ctx, "x")
	var actions []string
	for _, bad := range []string{"pat_bad", "pat_bad", "pat_bad", "pat_bad", "garbage"} {
		_, err := s.Verify(ctx, bad, "127.0.0.1")
		var ae *AuthError
		if !errors.As(err, &ae) {
			t.Fatalf("bad token: %v", err)
		}
		actions = append(actions, ae.Action)
	}
	if got := strings.Join(actions, ","); got != "auth.failed,,auth.locked_out,," {
		t.Fatalf("audit actions = %q", got)
	}
	if _, err := s.Verify(ctx, "pat_bad", "127.0.0.1"); !errors.Is(err, ErrLockedOut) {
		t.Fatalf("bad token while locked: %v, want ErrLockedOut", err)
	}
	if _, err := s.Verify(ctx, "garbage", "127.0.0.1"); !errors.Is(err, ErrLockedOut) {
		t.Fatalf("malformed token while locked: %v, want ErrLockedOut", err)
	}
	if _, err := s.Verify(ctx, secret, "127.0.0.1"); err != nil {
		t.Fatalf("valid token refused while the address is locked: %v", err)
	}
	if _, err := s.Verify(ctx, "pat_bad", "5.6.7.8"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("other address: %v, want ErrUnauthorized", err)
	}
	clock.advance(time.Minute + time.Second)
	if _, err := s.Verify(ctx, "pat_bad", "127.0.0.1"); !errors.Is(err, ErrUnauthorized) {
		t.Fatalf("after the lockout: %v, want ErrUnauthorized", err)
	}
}

// The failure count restarts after a window of one lockout period without a lockout.
func TestFailureWindowRestarts(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	s := NewTokenStore(&memTokens{}, clock.now, 3, time.Minute)
	s.Verify(ctx, "pat_bad", "a")
	s.Verify(ctx, "pat_bad", "a")
	clock.advance(time.Minute + time.Second)
	_, err := s.Verify(ctx, "pat_bad", "a")
	var ae *AuthError
	if !errors.As(err, &ae) || ae.Action != "auth.failed" {
		t.Fatalf("first failure of a new window: %+v", err)
	}
}

// memAudit is an in-memory AuditRepository.
type memAudit struct {
	rows []domain.AuditLog
	err  error
}

// Insert fails on a cancelled ctx, as the database does.
func (m *memAudit) Insert(ctx context.Context, l domain.AuditLog) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if m.err != nil {
		return m.err
	}
	m.rows = append(m.rows, l)
	return nil
}

func (m *memAudit) Recent(_ context.Context, limit int) ([]domain.AuditLog, error) {
	if limit > len(m.rows) {
		limit = len(m.rows)
	}
	return m.rows[:limit], nil
}

// The audit log never stores a secret, and a failed write is logged, not returned.
func TestAuditorRedactsAndSwallowsErrors(t *testing.T) {
	ctx := context.Background()
	clock := newClock()
	repo := &memAudit{}
	a := NewAuditor(repo, clock.now, nil)
	a.Record(ctx, "cli", "auth.token_created", "id", "token pat_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAA")
	if len(repo.rows) != 1 || strings.Contains(repo.rows[0].Detail, "pat_AAAA") || !repo.rows[0].CreatedAt.Equal(clock.t) {
		t.Fatalf("audit row = %+v", repo.rows)
	}
	var buf bytes.Buffer
	repo.err = errors.New("disk full")
	NewAuditor(repo, clock.now, slog.New(slog.NewTextHandler(&buf, nil))).Record(ctx, "a", "b", "c", "d")
	if !strings.Contains(buf.String(), "disk full") {
		t.Fatalf("failed write not logged: %q", buf.String())
	}
	var nilAuditor *Auditor
	nilAuditor.Record(ctx, "a", "b", "c", "d") // must not panic
}

// A request cancelled while its token is checked neither fails a valid token nor counts
// toward a lockout.
func TestVerifyIgnoresCancellation(t *testing.T) {
	clock := newClock()
	s := NewTokenStore(&memTokens{}, clock.now, 3, time.Minute)
	_, secret, _ := s.Create(context.Background(), "phone")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for i := 0; i < 5; i++ {
		if _, err := s.Verify(ctx, secret, "127.0.0.1"); err != nil {
			t.Fatalf("valid token on a cancelled request: %v", err)
		}
	}
	_, err := s.Verify(context.Background(), "pat_bad", "127.0.0.1")
	var ae *AuthError
	if !errors.As(err, &ae) || ae.Action != "auth.failed" {
		t.Fatalf("first bad token after cancelled valid ones: %+v, want the window's first failure", err)
	}
}

// An entry is stored even when the caller's ctx is already cancelled.
func TestAuditorRecordsOnCancelledContext(t *testing.T) {
	repo := &memAudit{}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	NewAuditor(repo, newClock().now, nil).Record(ctx, "phone", "approval.approve", "id", "")
	if len(repo.rows) != 1 {
		t.Fatalf("audit rows = %d, want 1", len(repo.rows))
	}
}

// Recent caps the limit at 500 and defaults to 100.
func TestAuditorRecentLimit(t *testing.T) {
	repo := &memAudit{rows: make([]domain.AuditLog, 600)}
	a := NewAuditor(repo, newClock().now, nil)
	for _, c := range []struct{ in, want int }{{0, 100}, {-1, 100}, {501, 100}, {500, 500}, {7, 7}} {
		got, _ := a.Recent(context.Background(), c.in)
		if len(got) != c.want {
			t.Errorf("Recent(%d) returned %d, want %d", c.in, len(got), c.want)
		}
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
