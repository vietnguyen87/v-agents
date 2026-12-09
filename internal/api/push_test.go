package api

import (
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/notification/webpush"
	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/storage/sqlite"
)

// pushRouter serves the push routes; the caller's token id comes from X-Test-Token
// (standing in for the bearer auth middleware).
func pushRouter(t *testing.T, enabled bool) (*gin.Engine, *gorm.DB, string) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, id := range []string{"tok-a", "tok-b"} {
		db.Create(&storage.ClientToken{ID: id, Name: id, TokenHash: "h-" + id, CreatedAt: time.Now().UTC()})
	}
	subs := testSubs(db)
	d := Deps{Audit: security.NewAuditor(sqlite.NewAuditRepo(db), domain.SystemClock, log), PushSubs: subs}
	if enabled {
		key, err := webpush.LoadOrCreateKey(context.Background(), sqlite.NewVAPIDKeyRepo(db))
		if err != nil {
			t.Fatal(err)
		}
		d.Push = webpush.New(key, "https://host.ts.net", false, subs, nil, log)
	}
	serverKey := ""
	if d.Push != nil {
		serverKey = d.Push.PublicKey()
	}
	s := &Server{d: d}
	r := gin.New()
	g := r.Group("/", func(c *gin.Context) {
		id := c.GetHeader("X-Test-Token")
		c.Set(ctxTokenID, id)
		c.Set(ctxClient, id)
	})
	g.GET("/push", s.pushInfo)
	g.POST("/push/status", s.pushStatus)
	g.POST("/push/subscriptions", s.pushSubscribe)
	g.POST("/push/subscriptions/delete", s.pushUnsubscribe)
	g.POST("/push/test", s.pushTest)
	return r, db, serverKey
}

func call(r *gin.Engine, token, method, path, body string) (int, map[string]any) {
	w := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Test-Token", token)
	r.ServeHTTP(w, req)
	var out map[string]any
	json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

const appleEndpoint = "https://web.push.apple.com/QGsecretdevicepath"

func subBody(endpoint string, p256dh, auth []byte, serverKey string) string {
	b, _ := json.Marshal(map[string]any{"endpoint": endpoint, "application_server_key": serverKey, "keys": map[string]string{
		"p256dh": base64.RawURLEncoding.EncodeToString(p256dh), "auth": base64.RawURLEncoding.EncodeToString(auth)}})
	return string(b)
}

func browserKeys() ([]byte, []byte) {
	k, _ := ecdh.P256().GenerateKey(rand.Reader)
	auth := make([]byte, 16)
	rand.Read(auth)
	return k.PublicKey().Bytes(), auth
}

func TestPushDisabled(t *testing.T) {
	r, db, _ := pushRouter(t, false)
	subs := testSubs(db)
	p, auth := browserKeys()
	if code, out := call(r, "tok-a", "GET", "/push", ""); code != 200 || out["enabled"] != false || out["public_key"] != nil {
		t.Fatalf("info: %d %v", code, out)
	}
	if code, out := call(r, "tok-a", "POST", "/push/subscriptions", subBody(appleEndpoint, p, auth, "")); code != http.StatusConflict || out["code"] != "push_disabled" {
		t.Fatalf("subscribe while disabled: %d %v", code, out)
	}
	if code, _ := call(r, "tok-a", "POST", "/push/test", `{"endpoint":"`+appleEndpoint+`"}`); code != http.StatusConflict {
		t.Fatalf("test while disabled: %d", code)
	}
	// Turning alerts off on the phone must still work: a row left from when push was on is removed.
	if err := subs.Upsert(context.Background(), "tok-a", appleEndpoint, p, auth, "old"); err != nil {
		t.Fatal(err)
	}
	if code, out := call(r, "tok-a", "POST", "/push/subscriptions/delete", `{"endpoint":"`+appleEndpoint+`"}`); code != 200 || out["deleted"] != true {
		t.Fatalf("delete while disabled: %d %v", code, out)
	}
	var n int64
	db.Model(&storage.PushSubscription{}).Count(&n)
	if n != 0 {
		t.Fatalf("%d rows left after delete", n)
	}
}

func TestPushSubscribeValidation(t *testing.T) {
	r, _, key := pushRouter(t, true)
	p, auth := browserKeys()
	padded := strings.Replace(subBody(appleEndpoint, p, auth, key), `"auth":"`+base64.RawURLEncoding.EncodeToString(auth),
		`"auth":"`+base64.URLEncoding.EncodeToString(auth), 1)
	cases := []struct {
		name, body string
		want       int
	}{
		{"valid", subBody(appleEndpoint, p, auth, key), 200},
		{"padded base64url", padded, 200},
		{"fcm", subBody("https://fcm.googleapis.com/fcm/send/abc", p, auth, key), 200},
		{"http endpoint", subBody("http://web.push.apple.com/x", p, auth, key), 400},
		{"unknown host", subBody("https://evil.example/x", p, auth, key), 400},
		{"ip literal", subBody("https://17.1.2.3/x", p, auth, key), 400},
		{"too long", subBody("https://web.push.apple.com/"+strings.Repeat("a", maxEndpointLen), p, auth, key), 400},
		{"not a point", subBody(appleEndpoint, append([]byte{4}, make([]byte, 64)...), auth, key), 400},
		{"compressed point", subBody(appleEndpoint, p[:33], auth, key), 400},
		{"short auth", subBody(appleEndpoint, p, auth[:15], key), 400},
		{"not json", "{", 400},
		{"no server key", subBody(appleEndpoint, p, auth, ""), 409},
		{"another server key", subBody(appleEndpoint, p, auth, "BAAA"+key[4:]), 409},
		{"padded server key", subBody(appleEndpoint, p, auth, key+"="), 200},
	}
	for _, c := range cases {
		if code, out := call(r, "tok-a", "POST", "/push/subscriptions", c.body); code != c.want {
			t.Errorf("%s: got %d %v, want %d", c.name, code, out, c.want)
		}
	}
	code, out := call(r, "tok-a", "GET", "/push", "")
	if code != 200 || out["enabled"] != true || len(out["public_key"].(string)) != 87 || len(out["key_hash"].(string)) != 16 {
		t.Fatalf("info: %d %v", code, out)
	}
}

func TestPushRoutesOnlyTouchTheCallersOwnDevice(t *testing.T) {
	r, db, key := pushRouter(t, true)
	p, auth := browserKeys()
	body := `{"endpoint":"` + appleEndpoint + `"}`
	if code, _ := call(r, "tok-a", "POST", "/push/subscriptions", subBody(appleEndpoint, p, auth, key)); code != 200 {
		t.Fatal("subscribe failed")
	}
	if _, out := call(r, "tok-b", "POST", "/push/status", body); out["subscribed"] != false {
		t.Fatalf("token b sees token a's device: %v", out)
	}
	if _, out := call(r, "tok-b", "POST", "/push/subscriptions/delete", body); out["deleted"] != false {
		t.Fatalf("token b deleted token a's device: %v", out)
	}
	if code, _ := call(r, "tok-b", "POST", "/push/test", body); code != http.StatusNotFound {
		t.Fatalf("token b tested token a's device: %d", code)
	}
	if _, out := call(r, "tok-a", "POST", "/push/status", body); out["subscribed"] != true {
		t.Fatalf("owner status: %v", out)
	}
	if _, out := call(r, "tok-a", "POST", "/push/subscriptions/delete", body); out["deleted"] != true {
		t.Fatalf("owner delete: %v", out)
	}

	var logs []storage.AuditLog
	db.Order("id").Find(&logs)
	var actions []string
	for _, l := range logs {
		actions = append(actions, l.Action)
		if strings.Contains(l.Target+l.Detail, "QGsecret") {
			t.Fatalf("audit entry carries the endpoint: %+v", l)
		}
		if l.Target != "web.push.apple.com" {
			t.Fatalf("audit target %q, want the push host", l.Target)
		}
	}
	if strings.Join(actions, ",") != "push.subscribe,push.unsubscribe" {
		t.Fatalf("audit actions %v", actions)
	}
}

func TestPushEndpointIsCanonicalAndOwnersCanAlwaysDelete(t *testing.T) {
	r, db, key := pushRouter(t, true)
	p, auth := browserKeys()
	call(r, "tok-a", "POST", "/push/subscriptions", subBody(appleEndpoint, p, auth, key))
	variant := "https://Web.Push.Apple.com:443/QGsecretdevicepath"
	if code, _ := call(r, "tok-a", "POST", "/push/subscriptions", subBody(variant, p, auth, key)); code != 200 {
		t.Fatalf("variant subscribe: %d", code)
	}
	var n int64
	db.Model(&storage.PushSubscription{}).Count(&n)
	if n != 1 {
		t.Fatalf("one device stored as %d rows", n)
	}
	if _, out := call(r, "tok-a", "POST", "/push/status", `{"endpoint":"`+variant+`"}`); out["subscribed"] != true {
		t.Fatalf("status by variant: %v", out)
	}
	// A non-default port is kept, so it never matches the default-port row.
	if _, out := call(r, "tok-a", "POST", "/push/status", `{"endpoint":"https://web.push.apple.com:8443/QGsecretdevicepath"}`); out["subscribed"] != false {
		t.Fatalf("status by another port: %v", out)
	}
	// A host outside today's allowlist can still be looked up and removed by its owner.
	if code, out := call(r, "tok-a", "POST", "/push/subscriptions/delete", `{"endpoint":"https://retired.example/x"}`); code != 200 || out["deleted"] != false {
		t.Fatalf("delete outside allowlist: %d %v", code, out)
	}
	if code, _ := call(r, "tok-a", "POST", "/push/status", `{"endpoint":"http://web.push.apple.com/x"}`); code != 400 {
		t.Fatalf("status over http: %d", code)
	}
}
