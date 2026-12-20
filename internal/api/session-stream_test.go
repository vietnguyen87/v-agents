package api

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestScreenDelta(t *testing.T) {
	cases := []struct {
		name      string
		prev, cur []string
		from      int
		tail      []string
		changed   bool
	}{
		{"identical", []string{"a", "b"}, []string{"a", "b"}, 2, []string{}, false},
		{"appended", []string{"a", "b"}, []string{"a", "b", "c"}, 2, []string{"c"}, true},
		{"last line rewritten", []string{"a", "b"}, []string{"a", "B"}, 1, []string{"B"}, true},
		{"shrunk", []string{"a", "b", "c"}, []string{"a"}, 1, []string{}, true},
		{"redrawn from the top", []string{"a", "b"}, []string{"x", "y"}, 0, []string{"x", "y"}, true},
		{"first frame", nil, []string{"a"}, 0, []string{"a"}, true},
	}
	for _, c := range cases {
		from, tail, changed := screenDelta(c.prev, c.cur)
		if from != c.from || !reflect.DeepEqual(tail, c.tail) || changed != c.changed {
			t.Errorf("%s: got (%d, %q, %t), want (%d, %q, %t)", c.name, from, tail, changed, c.from, c.tail, c.changed)
		}
	}
}

// A live session streams its screen once, nothing while it is unchanged, and only the
// changed tail afterwards; a bad token is refused.
func TestSessionStreamSendsOnlyChanges(t *testing.T) {
	dir := t.TempDir()
	screen := filepath.Join(dir, "screen")
	// write replaces the screen in one rename: os.WriteFile truncates first, and the stream's
	// capture-pane (cat) could read the empty file in between, which is a real "screen
	// cleared" frame (seen in CI as from 0, no lines).
	write := func(s string) {
		t.Helper()
		tmp := filepath.Join(dir, "screen.tmp")
		if err := os.WriteFile(tmp, []byte(s), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, screen); err != nil {
			t.Fatal(err)
		}
	}
	write("one\ntwo\n")
	script := "#!/bin/sh\nshift 2 # -L <socket>\ncase \"$1\" in\n has-session) exit 0;;\n display-message) echo '0||42|0';;\n capture-pane) cat '" + screen + "';;\nesac\n"
	srv := newGoldenServerTmux(t, script)
	ts := httptest.NewServer(srv.h)
	defer ts.Close()
	url := "ws" + strings.TrimPrefix(ts.URL, "http") + "/api/v1/sessions/sess-wait/stream"

	dial := func(token string) *websocket.Conn {
		conn, _, err := websocket.DefaultDialer.Dial(url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.WriteJSON(map[string]any{"type": "auth", "token": token, "lines": 100, "ansi": true}); err != nil {
			t.Fatal(err)
		}
		return conn
	}
	// read returns the next frame that is not a heartbeat.
	read := func(conn *websocket.Conn, wait time.Duration) (m map[string]any, err error) {
		conn.SetReadDeadline(time.Now().Add(wait))
		for {
			m = nil
			if err = conn.ReadJSON(&m); err != nil || m["type"] != "heartbeat" {
				return m, err
			}
		}
	}

	bad := dial("pat_wrong")
	defer bad.Close()
	if m, err := read(bad, 3*time.Second); err != nil || m["type"] != "error" {
		t.Fatalf("bad token got %v, %v; want an error frame", m, err)
	}

	conn := dial(srv.token)
	defer conn.Close()
	if m, err := read(conn, 3*time.Second); err != nil || m["type"] != "hello" {
		t.Fatalf("first frame %v, %v; want hello", m, err)
	}
	m, err := read(conn, 3*time.Second)
	if err != nil || m["type"] != "screen" || m["from"] != float64(0) || !reflect.DeepEqual(m["lines"], []any{"one", "two"}) ||
		m["live"] != true || m["alive"] != true {
		t.Fatalf("first screen = %v, %v", m, err)
	}
	// Nothing is sent while the terminal is unchanged, so after a few ticks the very next
	// frame is the delta: the new line only, after the two lines both screens share.
	time.Sleep(4 * sessionStreamTick)
	write("one\ntwo\nthree\n")
	m, err = read(conn, 3*time.Second)
	if err != nil || m["type"] != "screen" || m["from"] != float64(2) || !reflect.DeepEqual(m["lines"], []any{"three"}) {
		t.Fatalf("delta = %v, %v; want from 2, lines [three]", m, err)
	}
}
