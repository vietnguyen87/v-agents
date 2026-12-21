package claude

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
)

func assistantLine(ts, id, model string, in, out, read, write int64) string {
	return `{"type":"assistant","uuid":"u-` + id + `","timestamp":"` + ts + `","message":{"id":"` + id + `","model":"` + model +
		`","usage":{"input_tokens":` + itoa(in) + `,"output_tokens":` + itoa(out) + `,"cache_read_input_tokens":` + itoa(read) +
		`,"cache_creation_input_tokens":` + itoa(write) + `}}}`
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// Every transcript under ~/.claude/projects is listed, subagents included; a transcript's
// messages count once (the last chunk of a streamed message), by the local day of their
// timestamp, without Claude Code's own notices, user lines or overlong lines.
func TestSessionDaysByLocalDay(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".claude", "projects", "-Users-me-repo")
	if err := os.MkdirAll(filepath.Join(dir, "s1", "subagents"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "s1.jsonl")
	lines := []string{
		`{"type":"user","timestamp":"2026-12-20T16:00:00Z","message":{"role":"user","content":"hi, usage"}}`,
		assistantLine("2026-12-20T16:58:00Z", "m1", "claude-opus-5-5", 3, 1, 100, 10),
		assistantLine("2026-12-20T16:58:30Z", "m1", "claude-opus-5-5", 3, 40, 100, 10),
		assistantLine("2026-12-20T17:01:00Z", "m2", "claude-sonnet-5-5", 2, 7, 50, 0),
		assistantLine("2026-12-20T17:02:00Z", "e1", syntheticModel, 0, 0, 0, 0),
		`{"type":"assistant","usage":"` + strings.Repeat("x", maxTranscriptLine) + `"}`,
	}
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "s1", "subagents", "agent-a.jsonl"), []byte(lines[3]+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := (&Provider{}).SessionDays(path, time.FixedZone("ICT", 7*3600))
	if err != nil {
		t.Fatal(err)
	}
	want := []agent.DayUsage{
		{Day: "2026-12-20", InputTokens: 3, OutputTokens: 40, CacheReadTokens: 100, CacheCreationTokens: 10},
		{Day: "2026-12-21", InputTokens: 2, OutputTokens: 7, CacheReadTokens: 50},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("days %+v\nwant %+v", got, want)
	}
	files, err := (&Provider{}).SessionFiles()
	if err != nil || len(files) != 2 {
		t.Fatalf("files %+v, %v; want the transcript and its subagent", files, err)
	}
	if _, err := (&Provider{}).SessionDays("/etc/hosts", time.UTC); err == nil {
		t.Fatal("a path outside ~/.claude was read")
	}
}
