package hookclient

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
)

// Outside a hostd task the status line writes the two windows to the limits file (mode
// 0600, numbers only) and still prints the owner's line; the file reads back as limits
// observed when the status line wrote it.
func TestStatusLineOutsideATaskWritesTheLimitsFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), LimitsFileName)
	var out bytes.Buffer
	before := time.Now()
	StatusLine([]byte(statusInput), nil, path, "printf ok", &out, quick)
	if out.String() != "ok" {
		t.Fatalf("status line %q", out.String())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, leak := range []string{"secret-repo", "transcript", "cost", "opus", "spend"} {
		if strings.Contains(string(raw), leak) {
			t.Fatalf("file %s holds %q", raw, leak)
		}
	}
	if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", fi.Mode().Perm())
	}
	got, err := ReadLimitsFile(path)
	if err != nil || len(got) != 2 {
		t.Fatalf("read %+v, %v", got, err)
	}
	seen := got[0].ObservedAt
	if seen.Before(before.Truncate(time.Millisecond)) || seen.After(time.Now()) {
		t.Fatalf("observed %v, want the write time", seen)
	}
	want := []agent.Limit{
		{Window: "five_hour", UsedPercent: 9, WindowMinutes: 300, ResetsAt: time.Unix(1797762600, 0).UTC(), ObservedAt: seen},
		{Window: "seven_day", UsedPercent: 11, WindowMinutes: 10080, ResetsAt: time.Unix(1798074000, 0).UTC(), ObservedAt: seen},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("limits %+v\nwant %+v", got, want)
	}
	if left, _ := filepath.Glob(filepath.Join(filepath.Dir(path), ".limits-*")); len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

// In a hostd task the limits go to the daemon only; a null reading writes nothing; a file
// that cannot be written is silent.
func TestStatusLineLimitsFileOnlyOutsideATaskWithAReading(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, LimitsFileName)
	d := &fakeDaemon{}
	var out bytes.Buffer
	StatusLine([]byte(statusInput), d.serve(t), path, "", &out, quick)
	if paths, _ := d.posts(); len(paths) != 1 {
		t.Fatalf("posts %v", paths)
	}
	StatusLine([]byte(`{"rate_limits":null}`), nil, path, "", &out, quick)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("limits file written: %v", err)
	}
	StatusLine([]byte(statusInput), nil, filepath.Join(dir, "missing", LimitsFileName), "printf ok", &out, quick)
	if out.String() != "ok" {
		t.Fatalf("status line %q", out.String())
	}
}

// No path, no file, a directory, an oversized file or content of another shape is no
// reading, not an error.
func TestReadLimitsFileWithoutAReading(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for name, path := range map[string]string{
		"no path":     "",
		"no file":     filepath.Join(dir, "none.json"),
		"directory":   dir,
		"too big":     write("big.json", `{"observed_at_ms":1,"limits":{}}`+strings.Repeat(" ", maxLimitsFile)),
		"not JSON":    write("bad.json", `{"observed_at_ms":`),
		"no time":     write("notime.json", `{"limits":{"five_hour":{"used_percentage":1,"resets_at":5}}}`),
		"no windows":  write("empty.json", `{"observed_at_ms":1,"limits":{"five_hour":{"used_percentage":1}}}`),
		"limits text": write("text.json", `{"observed_at_ms":1,"limits":"9%"}`),
	} {
		if got, err := ReadLimitsFile(path); err != nil || got != nil {
			t.Errorf("%s: %+v, %v; want none", name, got, err)
		}
	}
}
