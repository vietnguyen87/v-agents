// Package security holds client authentication, secret redaction, filesystem
// boundaries and the audit log.
package security

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"personal-ai-workspace/internal/storage"
)

// TokenPrefix marks client tokens so they are easy to recognise and redact.
const TokenPrefix = "pat_"

var ErrUnauthorized = errors.New("unauthorized")

// NewSecret returns a random URL-safe secret with the given prefix (256 bits of entropy).
func NewSecret(prefix string) string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic("crypto/rand unavailable: " + err.Error())
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

// HashSecret returns the hex SHA-256 of a secret. Only hashes are stored.
func HashSecret(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// EqualHash compares two hashes in constant time.
func EqualHash(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// TokenStore issues, verifies, rotates and revokes single-user client tokens.
type TokenStore struct {
	db *gorm.DB

	mu       sync.Mutex
	failures map[string]*failure
	maxFail  int
	lockout  time.Duration
}

type failure struct {
	count int
	until time.Time
}

func NewTokenStore(db *gorm.DB, maxFailedAttempts int, lockout time.Duration) *TokenStore {
	return &TokenStore{db: db, failures: map[string]*failure{}, maxFail: maxFailedAttempts, lockout: lockout}
}

// Create issues a new token for a named client and returns the plaintext once.
func (s *TokenStore) Create(name string) (storage.ClientToken, string, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 {
		return storage.ClientToken{}, "", errors.New("client name must be 1-64 characters")
	}
	secret := NewSecret(TokenPrefix)
	rec := storage.ClientToken{ID: uuid.NewString(), Name: name, TokenHash: HashSecret(secret), CreatedAt: time.Now().UTC()}
	if err := s.db.Create(&rec).Error; err != nil {
		return rec, "", err
	}
	return rec, secret, nil
}

// Count returns the number of non-revoked tokens.
func (s *TokenStore) Count() int64 {
	var n int64
	s.db.Model(&storage.ClientToken{}).Where("revoked_at IS NULL").Count(&n)
	return n
}

func (s *TokenStore) List() ([]storage.ClientToken, error) {
	var out []storage.ClientToken
	return out, s.db.Order("created_at").Find(&out).Error
}

// Revoke disables a token immediately.
func (s *TokenStore) Revoke(id string) error {
	res := s.db.Model(&storage.ClientToken{}).Where("id = ? AND revoked_at IS NULL", id).Update("revoked_at", time.Now().UTC())
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return errors.New("token not found or already revoked")
	}
	return nil
}

// Rotate revokes a token and issues a replacement with the same name.
func (s *TokenStore) Rotate(id string) (storage.ClientToken, string, error) {
	var old storage.ClientToken
	if err := s.db.First(&old, "id = ? AND revoked_at IS NULL", id).Error; err != nil {
		return old, "", errors.New("token not found or already revoked")
	}
	rec, secret, err := s.Create(old.Name)
	if err != nil {
		return rec, "", err
	}
	return rec, secret, s.Revoke(id)
}

// Verify checks a presented token. remote identifies the caller for lockout
// accounting; repeated failures from the same remote are temporarily refused.
func (s *TokenStore) Verify(secret, remote string) (storage.ClientToken, error) {
	if s.lockedOut(remote) {
		return storage.ClientToken{}, errors.New("too many failed attempts; try again later")
	}
	if !strings.HasPrefix(secret, TokenPrefix) {
		s.fail(remote)
		return storage.ClientToken{}, ErrUnauthorized
	}
	var rec storage.ClientToken
	err := s.db.First(&rec, "token_hash = ? AND revoked_at IS NULL", HashSecret(secret)).Error
	if err != nil {
		s.fail(remote)
		return rec, ErrUnauthorized
	}
	s.clear(remote)
	now := time.Now().UTC()
	if rec.LastUsedAt == nil || now.Sub(*rec.LastUsedAt) > time.Minute {
		s.db.Model(&rec).Update("last_used_at", now)
	}
	return rec, nil
}

func (s *TokenStore) lockedOut(remote string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.failures[remote]
	return f != nil && time.Now().Before(f.until)
}

func (s *TokenStore) fail(remote string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.failures[remote]
	if f == nil {
		f = &failure{}
		s.failures[remote] = f
	}
	f.count++
	if s.maxFail > 0 && f.count >= s.maxFail {
		f.until = time.Now().Add(s.lockout)
		f.count = 0
	}
}

func (s *TokenStore) clear(remote string) {
	s.mu.Lock()
	delete(s.failures, remote)
	s.mu.Unlock()
}
