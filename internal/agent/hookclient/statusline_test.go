package hookclient

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// statusInput is a Claude Code status line input (shape verified with 2.1.334), with fields
// that must never leave the status line process.
const statusInput = `{"session_id":"s","transcript_path":"/Users/me/.claude/projects/p/s.jsonl","cwd":"/Users/me/secret-repo",
"model":{"id":"claude-opus-5-5"},"cost":{"total_cost_usd":1.5},
"rate_limits":{"five_hour":{"used_percentage":9,"resets_at":1797762600},"seven_day":{"used_percentage":11,"resets_at":1798074000},
"spend_limit":{"used_usd":3}}}`

func TestLimitsPayloadKeepsOnlyTheTwoWindows(t *testing.T) {
	got := LimitsPayload([]byte(statusInput))
	want := `{"five_hour":{"used_percentage":9,"resets_at":1797762600},"seven_day":{"used_percentage":11,"resets_at":1798074000}}`
	if string(got) != want {
		t.Fatalf("payload %s\nwant    %s", got, want)
	}
	for _, c := range []struct{ name, in, want string }{
		{"null until the first reply", `{"rate_limits":null}`, ""},
		{"no rate_limits", `{"model":{"id":"x"}}`, ""},
		{"one window null", `{"rate_limits":{"five_hour":null,"seven_day":{"used_percentage":2,"resets_at":5}}}`, `{"seven_day":{"used_percentage":2,"resets_at":5}}`},
		{"no percentage", `{"rate_limits":{"five_hour":{"resets_at":5}}}`, ""},
		{"no reset time", `{"rate_limits":{"five_hour":{"used_percentage":1}}}`, ""},
		{"not JSON", `garbage`, ""},
	} {
		if got := string(LimitsPayload([]byte(c.in))); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// fakeDaemon records the hook posts it gets and answers after delay.
type fakeDaemon struct {
	mu    sync.Mutex
	paths []string
	bodys []string
	delay time.Duration
}

func (f *fakeDaemon) serve(t *testing.T) *Client {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path+"?"+r.URL.RawQuery+" "+r.Header.Get("X-Hook-Token"))
		f.bodys = append(f.bodys, string(b))
		f.mu.Unlock()
		time.Sleep(f.delay)
		w.Write([]byte(`{}`))
	}))
	t.Cleanup(srv.Close)
	return &Client{URL: srv.URL, Token: "tok", TaskID: "t1"}
}

func (f *fakeDaemon) posts() ([]string, []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...), append([]string(nil), f.bodys...)
}

var quick = StatusLineTimes{Post: 300 * time.Millisecond, Run: time.Second}

// The two windows go to the daemon as a StatusLine event; the owner's command gets the same
// input and its output is the status line.
func TestStatusLinePostsLimitsAndRunsTheOwnersCommand(t *testing.T) {
	d := &fakeDaemon{}
	var out bytes.Buffer
	StatusLine([]byte(statusInput), d.serve(t), "", `printf 'line:'; head -c 13`, &out, quick)
	if out.String() != `line:{"session_id"` {
		t.Fatalf("status line %q", out.String())
	}
	paths, bodys := d.posts()
	if len(paths) != 1 || paths[0] != "/api/v1/hooks/claude/StatusLine?task_id=t1 tok" {
		t.Fatalf("posts %v", paths)
	}
	var sent map[string]any
	if err := json.Unmarshal([]byte(bodys[0]), &sent); err != nil || len(sent) != 2 {
		t.Fatalf("body %s", bodys[0])
	}
	for _, leak := range []string{"secret-repo", "transcript", "cost", "opus", "spend"} {
		if strings.Contains(bodys[0], leak) {
			t.Fatalf("body %s holds %q", bodys[0], leak)
		}
	}
}

// No owner command prints nothing; no reading posts nothing; outside a hostd task (no
// client) the owner's command still runs.
func TestStatusLineWithoutCommandReadingOrDaemon(t *testing.T) {
	d := &fakeDaemon{}
	var out bytes.Buffer
	StatusLine([]byte(statusInput), d.serve(t), "", "", &out, quick)
	if out.Len() != 0 {
		t.Fatalf("printed %q without a command", out.String())
	}
	StatusLine([]byte(`{"rate_limits":null}`), d.serve(t), "", "printf ok", &out, quick)
	if paths, _ := d.posts(); len(paths) != 1 || out.String() != "ok" {
		t.Fatalf("posts %v out %q: a null reading must not be posted", paths, out.String())
	}
	out.Reset()
	StatusLine([]byte(statusInput), nil, "", "printf ok", &out, quick)
	if out.String() != "ok" {
		t.Fatalf("out %q without a daemon client", out.String())
	}
}

// A slow or missing daemon never holds the line beyond the post wait, and a hanging
// owner command is cut at its timeout with nothing printed.
func TestStatusLineTimeouts(t *testing.T) {
	slow := &fakeDaemon{delay: 2 * time.Second}
	var out bytes.Buffer
	start := time.Now()
	StatusLine([]byte(statusInput), slow.serve(t), "", "printf ok", &out, quick)
	if took := time.Since(start); took > time.Second || out.String() != "ok" {
		t.Fatalf("slow daemon: took %v, out %q", took, out.String())
	}
	out.Reset()
	down := &Client{URL: "http://127.0.0.1:1", Token: "tok", TaskID: "t1"}
	StatusLine([]byte(statusInput), down, "", "printf ok", &out, quick)
	if out.String() != "ok" {
		t.Fatalf("daemon down: out %q", out.String())
	}
	out.Reset()
	start = time.Now()
	StatusLine([]byte(statusInput), nil, "", "printf early; sleep 5", &out, StatusLineTimes{Post: quick.Post, Run: 300 * time.Millisecond})
	if took := time.Since(start); took > 2*time.Second || out.Len() != 0 {
		t.Fatalf("hanging command: took %v, out %q", took, out.String())
	}
}
