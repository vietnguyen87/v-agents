package webpush

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"sync"
	"testing"
	"time"
)

func mustB64(t *testing.T, s string) []byte {
	t.Helper()
	b, err := b64.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		t.Fatalf("decode %q: %v", s, err)
	}
	return b
}

// decrypt is the receiving side of RFC 8291 (one record), used to check what was sent.
func decrypt(uaPriv *ecdh.PrivateKey, authSecret, body []byte) ([]byte, error) {
	if len(body) < 21 {
		return nil, errors.New("short body")
	}
	salt, rs, idlen := body[:16], binary.BigEndian.Uint32(body[16:20]), int(body[20])
	if rs != recordSize || len(body) < 21+idlen {
		return nil, errors.New("bad header")
	}
	asPub, ct := body[21:21+idlen], body[21+idlen:]
	as, err := ecdh.P256().NewPublicKey(asPub)
	if err != nil {
		return nil, err
	}
	secret, err := uaPriv.ECDH(as)
	if err != nil {
		return nil, err
	}
	info := append(append([]byte("WebPush: info\x00"), uaPriv.PublicKey().Bytes()...), asPub...)
	ikm, _ := hkdf.Key(sha256.New, secret, authSecret, string(info), 32)
	cek, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: aes128gcm\x00", 16)
	nonce, _ := hkdf.Key(sha256.New, ikm, salt, "Content-Encoding: nonce\x00", 12)
	block, _ := aes.NewCipher(cek)
	gcm, _ := cipher.NewGCM(block)
	plain, err := gcm.Open(nil, nonce, ct, nil)
	if err != nil {
		return nil, err
	}
	plain = bytes.TrimRight(plain, "\x00")
	if len(plain) == 0 || plain[len(plain)-1] != 0x02 {
		return nil, errors.New("missing last-record delimiter")
	}
	return plain[:len(plain)-1], nil
}

func TestEncryptMatchesRFC8291Vector(t *testing.T) {
	asPriv, err := ecdh.P256().NewPrivateKey(mustB64(t, "yfWPiYE-n46HLnH0KqZOF1fJJU3MYrct3AELtAQ-oRw"))
	if err != nil {
		t.Fatal(err)
	}
	uaPub := mustB64(t, "BCVxsr7N_eNgVRqvHtD0zTZsEc6-VV-JvLexhqUzORcxaOzi6-AYWXvTBHm4bjyPjs7Vd8pZGH6SRpkNtoIAiw4")
	auth := mustB64(t, "BTBZMqHH6r4Tts7J_aSIgg")
	salt := mustB64(t, "DGv6ra1nlYgDCS1FRnbzlw")
	want := mustB64(t, "DGv6ra1nlYgDCS1FRnbzlwAAEABBBP4z9KsN6nGRTbVYI_c7VJSPQTBtkgcy27ml"+
		"mlMoZIIgDll6e3vCYLocInmYWAmS6TlzAC8wEqKK6PBru3jl7A_yl95bQpu6cVPT"+
		"pK4Mqgkf1CXztLVBSt2Ks3oZwbuwXPXLWyouBWLVWGNWQexSgSxsj_Qulcy4a-fN")

	got, err := encrypt(uaPub, auth, []byte("When I grow up, I want to be a watermelon"), salt, asPriv)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Fatalf("body differs from RFC 8291 section 5\n got %s\nwant %s", b64.EncodeToString(got), b64.EncodeToString(want))
	}

	uaPriv, _ := ecdh.P256().NewPrivateKey(mustB64(t, "q1dXpw3UpT5VOmu_cf_v6ih07Aems3njxI-JWgLcM94"))
	plain, err := decrypt(uaPriv, auth, got)
	if err != nil || string(plain) != "When I grow up, I want to be a watermelon" {
		t.Fatalf("decrypt: %q %v", plain, err)
	}
}

func TestEncryptMessageRoundTripAndLimits(t *testing.T) {
	ua, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	msg := []byte(`{"title":"Fix login","body":"Completed"}`)
	a, err := encryptMessage(ua.PublicKey().Bytes(), auth, msg)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := encryptMessage(ua.PublicKey().Bytes(), auth, msg)
	if bytes.Equal(a, b) {
		t.Fatal("two messages share salt and key")
	}
	if plain, err := decrypt(ua, auth, a); err != nil || !bytes.Equal(plain, msg) {
		t.Fatalf("round trip: %q %v", plain, err)
	}
	if _, err := encryptMessage(ua.PublicKey().Bytes(), auth, make([]byte, recordSize-16)); err == nil {
		t.Fatal("payload larger than one record was accepted")
	}
	if _, err := encryptMessage([]byte{4, 1, 2}, auth, msg); err == nil {
		t.Fatal("invalid subscription key was accepted")
	}
}

// verifyJWT checks an ES256 token against pub and returns its claims.
func verifyJWT(t *testing.T, token string, pub *ecdsa.PublicKey) map[string]any {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		t.Fatalf("token has %d parts", len(parts))
	}
	var head map[string]string
	json.Unmarshal(mustB64(t, parts[0]), &head)
	if head["alg"] != "ES256" || head["typ"] != "JWT" {
		t.Fatalf("header %v", head)
	}
	sig := mustB64(t, parts[2])
	if len(sig) != 64 {
		t.Fatalf("signature is %d bytes, want raw R||S (64)", len(sig))
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(pub, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		t.Fatal("signature does not verify")
	}
	var claims map[string]any
	json.Unmarshal(mustB64(t, parts[1]), &claims)
	return claims
}

func TestVAPIDTokenVerifiesAndIsReusedForAnHour(t *testing.T) {
	key, err := LoadOrCreateKey(context.Background(), &memKeys{})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	v := newVAPID(key, "https://host.ts.net")
	v.now = func() time.Time { return now }

	h1, err := v.header("https://web.push.apple.com")
	if err != nil {
		t.Fatal(err)
	}
	jwt, k, ok := strings.Cut(strings.TrimPrefix(h1, "vapid t="), ", k=")
	if !ok || !strings.HasPrefix(h1, "vapid t=") || k != b64.EncodeToString(publicPoint(key)) || len(mustB64(t, k)) != 65 {
		t.Fatalf("header %q", h1)
	}
	claims := verifyJWT(t, jwt, &key.PublicKey)
	if claims["aud"] != "https://web.push.apple.com" || claims["sub"] != "https://host.ts.net" ||
		int64(claims["exp"].(float64)) != now.Add(12*time.Hour).Unix() {
		t.Fatalf("claims %v", claims)
	}

	now = now.Add(59 * time.Minute)
	if h2, _ := v.header("https://web.push.apple.com"); h2 != h1 {
		t.Fatal("token renewed within the hour")
	}
	if other, _ := v.header("https://fcm.googleapis.com"); other == h1 {
		t.Fatal("one token shared across push services")
	}
	now = now.Add(2 * time.Minute)
	if h3, _ := v.header("https://web.push.apple.com"); h3 == h1 {
		t.Fatal("token not renewed after an hour")
	}
}

// memKeys is an in-memory KeyStore with insert-if-absent semantics.
type memKeys struct {
	mu  sync.Mutex
	pem string
}

func (m *memKeys) Get(context.Context) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.pem, nil
}

func (m *memKeys) InsertIfAbsent(_ context.Context, pem string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.pem == "" {
		m.pem = pem
	}
	return nil
}

func TestLoadOrCreateKeyIsStable(t *testing.T) {
	keys := &memKeys{}
	a, err := LoadOrCreateKey(context.Background(), keys)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadOrCreateKey(context.Background(), keys)
	if err != nil {
		t.Fatal(err)
	}
	if !a.Equal(b) {
		t.Fatal("second load created another key")
	}
	if h := keyHash(publicPoint(a)); len(h) != 16 || strings.Trim(h, "0123456789abcdef") != "" {
		t.Fatalf("key hash %q", h)
	}
}

// Concurrent first loads agree on one key.
func TestLoadOrCreateKeyConcurrentFirstUse(t *testing.T) {
	keys := &memKeys{}
	got := make([]*ecdsa.PrivateKey, 8)
	var wg sync.WaitGroup
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got[i], _ = LoadOrCreateKey(context.Background(), keys)
		}()
	}
	wg.Wait()
	for _, k := range got[1:] {
		if k == nil || !k.Equal(got[0]) {
			t.Fatal("concurrent first loads returned different keys")
		}
	}
}

func TestLoadOrCreateKeyRejectsBadStoredValue(t *testing.T) {
	if _, err := LoadOrCreateKey(context.Background(), &memKeys{pem: "not pem"}); err == nil {
		t.Fatal("a non-PEM stored value was accepted")
	}
}
