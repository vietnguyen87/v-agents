package webpush

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"sync"
	"time"
)

// recordSize is the RFC 8188 record size announced in the header. A push message is a
// single record, so the plaintext plus delimiter and tag must fit in it.
const recordSize = 4096

var b64 = base64.RawURLEncoding

// encrypt seals plaintext for one subscription with RFC 8291 (aes128gcm, one record).
// uaPub is the subscription's p256dh key, authSecret its auth value; salt (16 bytes) and
// the ephemeral sender key are fresh per message and passed in so tests can use the RFC
// vector.
func encrypt(uaPub, authSecret, plaintext, salt []byte, ephemeral *ecdh.PrivateKey) ([]byte, error) {
	if len(salt) != 16 {
		return nil, errors.New("salt must be 16 bytes")
	}
	if len(plaintext)+1+16 > recordSize {
		return nil, errors.New("push payload too large")
	}
	ua, err := ecdh.P256().NewPublicKey(uaPub)
	if err != nil {
		return nil, errors.New("invalid subscription key")
	}
	secret, err := ephemeral.ECDH(ua)
	if err != nil {
		return nil, err
	}
	asPub := ephemeral.PublicKey().Bytes()

	keyInfo := append(append([]byte("WebPush: info\x00"), uaPub...), asPub...)
	ikm, err := hkdf.Key(sha256.New, secret, authSecret, string(keyInfo), 32)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}

	// Header: salt | rs (uint32) | idlen | keyid (the sender's public key).
	out := make([]byte, 0, 16+4+1+len(asPub)+len(plaintext)+1+16)
	out = append(out, salt...)
	out = binary.BigEndian.AppendUint32(out, recordSize)
	out = append(out, byte(len(asPub)))
	out = append(out, asPub...)
	record := append(append(make([]byte, 0, len(plaintext)+1), plaintext...), 0x02) // last-record delimiter
	return gcm.Seal(out, nonce, record, nil), nil
}

// encryptMessage seals plaintext with a fresh salt and ephemeral key.
func encryptMessage(uaPub, authSecret, plaintext []byte) ([]byte, error) {
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	eph, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return encrypt(uaPub, authSecret, plaintext, salt, eph)
}

// KeyStore keeps the VAPID private key (PEM, PKCS#8). Keeping it in the database means
// hostd backup/restore carries it along.
type KeyStore interface {
	// Get returns the stored key, "" when there is none.
	Get(ctx context.Context) (string, error)
	// InsertIfAbsent stores pem unless a key is already stored.
	InsertIfAbsent(ctx context.Context, pem string) error
}

// LoadOrCreateKey returns the VAPID key, creating and storing it on first use. Concurrent
// first calls agree on one key: the insert does nothing when a key already exists, and
// every caller reads back the stored one.
func LoadOrCreateKey(ctx context.Context, store KeyStore) (*ecdsa.PrivateKey, error) {
	stored, err := store.Get(ctx)
	if err == nil && stored == "" {
		stored, err = createKey(ctx, store)
	}
	if err != nil {
		return nil, fmt.Errorf("vapid key: %w", err)
	}
	blk, _ := pem.Decode([]byte(stored))
	if blk == nil {
		return nil, errors.New("vapid key: stored value is not PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("vapid key: %w", err)
	}
	k, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || k.Curve != elliptic.P256() {
		return nil, errors.New("vapid key: not a P-256 key")
	}
	return k, nil
}

// createKey stores a new P-256 key unless another caller stored one first, and returns
// whichever key is stored.
func createKey(ctx context.Context, store KeyStore) (string, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return "", err
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return "", err
	}
	if err := store.InsertIfAbsent(ctx, string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der}))); err != nil {
		return "", err
	}
	stored, err := store.Get(ctx)
	if err == nil && stored == "" {
		err = errors.New("stored key not found")
	}
	return stored, err
}

// publicPoint returns the uncompressed (65-byte) public point of k.
func publicPoint(k *ecdsa.PrivateKey) []byte {
	pub, err := k.PublicKey.ECDH()
	if err != nil {
		panic(err) // a P-256 key always converts
	}
	return pub.Bytes()
}

// keyHash identifies a VAPID public key in stored subscriptions: the first 16 hex
// characters of SHA-256 over the public point.
func keyHash(pub []byte) string {
	sum := sha256.Sum256(pub)
	return hex.EncodeToString(sum[:])[:16]
}

// vapidTTL is the JWT lifetime (Apple rejects more than 24 h); vapidRenew is how long a
// token is reused (Apple asks for at most one new token per hour).
const (
	vapidTTL   = 12 * time.Hour
	vapidRenew = time.Hour
)

// vapid signs RFC 8292 tokens and caches one per push service origin.
type vapid struct {
	key     *ecdsa.PrivateKey
	pub     string // base64url public point, the "k" parameter
	subject string
	now     func() time.Time

	mu    sync.Mutex
	cache map[string]vapidToken
}

type vapidToken struct {
	jwt    string
	issued time.Time
}

func newVAPID(key *ecdsa.PrivateKey, subject string) *vapid {
	return &vapid{key: key, pub: b64.EncodeToString(publicPoint(key)), subject: subject, now: time.Now,
		cache: map[string]vapidToken{}}
}

// header returns the Authorization value for a push service origin (aud).
func (v *vapid) header(aud string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	now := v.now()
	if t, ok := v.cache[aud]; ok && now.Sub(t.issued) < vapidRenew {
		return "vapid t=" + t.jwt + ", k=" + v.pub, nil
	}
	jwt, err := v.sign(aud, now)
	if err != nil {
		return "", err
	}
	v.cache[aud] = vapidToken{jwt: jwt, issued: now}
	return "vapid t=" + jwt + ", k=" + v.pub, nil
}

// sign builds an ES256 JWT; the signature is raw R||S (64 bytes), not ASN.1.
func (v *vapid) sign(aud string, now time.Time) (string, error) {
	head := b64.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, err := json.Marshal(map[string]any{"aud": aud, "exp": now.Add(vapidTTL).Unix(), "sub": v.subject})
	if err != nil {
		return "", err
	}
	signing := head + "." + b64.EncodeToString(claims)
	digest := sha256.Sum256([]byte(signing))
	r, s, err := ecdsa.Sign(rand.Reader, v.key, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return signing + "." + b64.EncodeToString(sig), nil
}
