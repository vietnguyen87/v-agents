package api

import (
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

func goldenGet(t *testing.T, srv goldenServer, path string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Host = "127.0.0.1:8080"
	req.Header.Set("Authorization", "Bearer "+srv.token)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	srv.h.ServeHTTP(w, req)
	return w
}

func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(strings.NewReader(string(b)))
	if err != nil {
		t.Fatalf("body is not gzip: %v", err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestJSONIsGzippedOnlyWhenAccepted(t *testing.T) {
	srv := newGoldenServer(t)
	plain := goldenGet(t, srv, "/api/v1/notifications", nil)
	if plain.Header().Get("Content-Encoding") != "" || !slices.Contains(plain.Header().Values("Vary"), "Accept-Encoding") {
		t.Fatalf("without Accept-Encoding: encoding %q, Vary %q", plain.Header().Get("Content-Encoding"), plain.Header().Values("Vary"))
	}
	w := goldenGet(t, srv, "/api/v1/notifications", map[string]string{"Accept-Encoding": "br, gzip;q=0.8"})
	if w.Code != http.StatusOK || w.Header().Get("Content-Encoding") != "gzip" || w.Header().Get("Content-Length") != "" {
		t.Fatalf("gzip response: %d, encoding %q, length %q", w.Code, w.Header().Get("Content-Encoding"), w.Header().Get("Content-Length"))
	}
	if got := gunzip(t, w.Body.Bytes()); string(got) != plain.Body.String() {
		t.Fatalf("decompressed body differs from the plain one:\n%s\n%s", got, plain.Body.String())
	}
	if w.Body.Len() >= plain.Body.Len() {
		t.Errorf("gzip body %d bytes, plain %d", w.Body.Len(), plain.Body.Len())
	}
	if refused := goldenGet(t, srv, "/api/v1/notifications", map[string]string{"Accept-Encoding": "gzip;q=0"}); refused.Header().Get("Content-Encoding") != "" {
		t.Error("gzip;q=0 still got gzip")
	}
}

// Terminal output and diffs mix text an agent (or a prompt injection) controls with
// possible secrets; compressing them would make a size oracle.
func TestOutputAndDiffAreNeverGzipped(t *testing.T) {
	srv := newGoldenServer(t)
	for _, p := range []string{"/api/v1/sessions/sess-done/output", "/api/v1/tasks/task-done/diff"} {
		w := goldenGet(t, srv, p, map[string]string{"Accept-Encoding": "gzip"})
		if w.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s: %d gzip", p, w.Code)
		}
		if !json.Valid(w.Body.Bytes()) {
			t.Errorf("%s: body is not plain JSON: %.100q", p, w.Body.String())
		}
	}
}

func TestCORSVaryKeepsOrigin(t *testing.T) {
	srv := newGoldenServer(t)
	w := goldenGet(t, srv, "/api/v1/notifications", map[string]string{"Accept-Encoding": "gzip", "Origin": "http://127.0.0.1:8080"})
	vary := w.Header().Values("Vary")
	if !slices.Contains(vary, "Origin") || !slices.Contains(vary, "Accept-Encoding") {
		t.Fatalf("Vary = %q, want Origin and Accept-Encoding", vary)
	}
}

func TestStaticFilesETagAndRange(t *testing.T) {
	js := strings.Repeat("console.log('v-agents');\n", 200)
	h := NewRouter(Deps{WebFS: fstest.MapFS{"app.js": {Data: []byte(js)}, "index.html": {Data: []byte("<html></html>")}}})
	get := func(path string, hdr map[string]string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.Host = "127.0.0.1:8080"
		for k, v := range hdr {
			req.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		return w
	}

	first := get("/app.js", map[string]string{"Accept-Encoding": "gzip"})
	tag := first.Header().Get("ETag")
	if first.Code != http.StatusOK || !strings.HasPrefix(tag, `W/"`) || first.Header().Get("Content-Encoding") != "gzip" ||
		string(gunzip(t, first.Body.Bytes())) != js {
		t.Fatalf("first load: %d, ETag %q, encoding %q", first.Code, tag, first.Header().Get("Content-Encoding"))
	}
	again := get("/app.js", map[string]string{"Accept-Encoding": "gzip", "If-None-Match": tag})
	if again.Code != http.StatusNotModified || again.Body.Len() != 0 || again.Header().Get("Content-Encoding") != "" {
		t.Fatalf("revalidation: %d, %d bytes, encoding %q", again.Code, again.Body.Len(), again.Header().Get("Content-Encoding"))
	}
	if root := get("/", map[string]string{"If-None-Match": get("/", nil).Header().Get("ETag")}); root.Code != http.StatusNotModified {
		t.Errorf("GET / revalidation: %d", root.Code)
	}

	part := get("/app.js", map[string]string{"Accept-Encoding": "gzip", "Range": "bytes=0-9"})
	if part.Code != http.StatusPartialContent || part.Header().Get("Content-Encoding") != "" || part.Body.String() != js[:10] {
		t.Fatalf("range: %d, encoding %q, body %q", part.Code, part.Header().Get("Content-Encoding"), part.Body.String())
	}
}

// Both WebSockets still upgrade through the middleware when the browser offers gzip, and
// hello carries the hostd version the app compares to reload after a deploy.
func TestStreamsUpgradeWithGzipOffered(t *testing.T) {
	srv := newGoldenServer(t)
	ts := httptest.NewServer(srv.h)
	defer ts.Close()
	hdr := http.Header{"Accept-Encoding": {"gzip, deflate"}}
	for _, p := range []string{"/api/v1/events/stream", "/api/v1/sessions/sess-wait/stream"} {
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(ts.URL, "http")+p, hdr)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		if err := conn.WriteJSON(map[string]any{"type": "auth", "token": srv.token}); err != nil {
			t.Fatal(err)
		}
		conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		var m map[string]any
		if err := conn.ReadJSON(&m); err != nil || m["type"] != "hello" || m["version"] != "golden" {
			t.Errorf("%s: first frame %v, %v; want hello with version", p, m, err)
		}
		conn.Close()
	}
}

// TestWireSizes logs what the phone's main reads cost on the wire, raw and gzip, on the
// golden fixture (go test -run WireSizes -v). The fixture is small; real numbers come from
// a clone of the live database.
func TestWireSizes(t *testing.T) {
	srv := newGoldenServer(t)
	for _, p := range []string{"/api/v1/notifications?limit=200", "/api/v1/sessions?with_task=1",
		"/api/v1/tasks?archived=1", "/api/v1/tasks/task-wait"} {
		raw := goldenGet(t, srv, p, nil)
		gz := goldenGet(t, srv, p, map[string]string{"Accept-Encoding": "gzip"})
		if raw.Code != http.StatusOK || gz.Header().Get("Content-Encoding") != "gzip" {
			t.Fatalf("%s: %d, encoding %q", p, raw.Code, gz.Header().Get("Content-Encoding"))
		}
		t.Logf("%-36s raw %6d B  gzip %6d B", p, raw.Body.Len(), gz.Body.Len())
	}
}

// A handler that sends its headers before writing gets no gzip: once they are out, the
// body must stay plain or the client would get compressed bytes it cannot read.
func TestNoGzipAfterHeadersWereSent(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use((&Server{}).compress)
	r.GET("/x", func(c *gin.Context) {
		c.Header("Content-Type", "application/json")
		c.Writer.WriteHeaderNow()
		c.Writer.Write([]byte(`{"ok":true}`))
	})
	req := httptest.NewRequest(http.MethodGet, "/x", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Header().Get("Content-Encoding") != "" || w.Body.String() != `{"ok":true}` {
		t.Fatalf("encoding %q, body %q", w.Header().Get("Content-Encoding"), w.Body.String())
	}
}

// The streams' hello names the web app build, so a rebuilt app.js changes it even when
// the hostd version constant does not.
func TestWebHashFollowsTheFiles(t *testing.T) {
	a := webHash(webETags(fstest.MapFS{"app.js": {Data: []byte("v1")}, "index.html": {Data: []byte("x")}}))
	b := webHash(webETags(fstest.MapFS{"app.js": {Data: []byte("v2")}, "index.html": {Data: []byte("x")}}))
	again := webHash(webETags(fstest.MapFS{"app.js": {Data: []byte("v1")}, "index.html": {Data: []byte("x")}}))
	if a == b || a != again || len(a) != 12 {
		t.Fatalf("hashes %q %q %q", a, b, again)
	}
}
