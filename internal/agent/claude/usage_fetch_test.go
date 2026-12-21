package claude

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// localResult is the print-mode result of /usage in Claude Code 2.1.334, trimmed: a local
// command, no turn and no tokens.
const localResult = `{"is_error":false,"num_turns":0,"total_cost_usd":0,"usage":{"input_tokens":0,"output_tokens":0},"result":"Current session: 3% used"}`

func TestCheckUsageResult(t *testing.T) {
	var spent atomic.Bool
	if err := checkUsageResult([]byte(localResult), &spent); err != nil || spent.Load() {
		t.Fatalf("local command: %v, spent %v", err, spent.Load())
	}
	if err := checkUsageResult([]byte(`{"is_error":true,"num_turns":0}`), &spent); err == nil || spent.Load() {
		t.Fatalf("error result: %v, spent %v", err, spent.Load())
	}
	if err := checkUsageResult([]byte(`garbage`), &spent); err == nil || spent.Load() {
		t.Fatalf("unknown result: %v", err)
	}
	if err := checkUsageResult([]byte(`{"is_error":false,"num_turns":1,"usage":{"input_tokens":9,"output_tokens":2}}`), &spent); !errors.Is(err, errUsageSpent) || !spent.Load() {
		t.Fatalf("model turn: %v, spent %v", err, spent.Load())
	}
}

// fakeClaude writes a claude script that records its arguments and working directory,
// rewrites ~/.claude.json with the usage cache as Claude Code does, and prints result.
func fakeClaude(t *testing.T, result string) (script, record string) {
	t.Helper()
	dir := t.TempDir()
	script, record = filepath.Join(dir, "claude"), filepath.Join(dir, "args")
	body := "#!/bin/sh\npwd > '" + record + "'\necho \"$@\" >> '" + record + "'\ncat > \"$HOME/.claude.json\" <<'JSON'\n" +
		usageCache("acc-1", "acc-1") + "\nJSON\nprintf '%s' '" + result + "'\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	return script, record
}

// FetchLimits runs /usage without a session, user settings or MCP servers, in the probe
// directory, and returns the cache Claude Code rewrote.
func TestFetchLimitsRunsUsageAndReadsTheCache(t *testing.T) {
	writeClaudeJSON(t, "")
	script, record := fakeClaude(t, localResult)
	probe := filepath.Join(t.TempDir(), "usage-probe")
	got, err := (&Provider{Path: script, UsageProbeDir: probe}).FetchLimits(context.Background())
	if err != nil || len(got) != 2 || got[0].Window != "five_hour" || got[0].UsedPercent != 2 {
		t.Fatalf("limits %+v, %v", got, err)
	}
	raw, _ := os.ReadFile(record)
	lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
	wantDir, _ := filepath.EvalSymlinks(probe)
	if gotDir, _ := filepath.EvalSymlinks(lines[0]); gotDir != wantDir {
		t.Fatalf("ran in %s, want %s", lines[0], probe)
	}
	if lines[1] != strings.Join(usageArgs, " ") {
		t.Fatalf("args %q", lines[1])
	}
}

// A run that spent a model turn turns fetching off; no probe directory or no executable
// fetches nothing.
func TestFetchLimitsStopsAfterAModelTurn(t *testing.T) {
	writeClaudeJSON(t, "")
	script, record := fakeClaude(t, `{"is_error":false,"num_turns":1,"usage":{"input_tokens":5,"output_tokens":1}}`)
	p := &Provider{Path: script, UsageProbeDir: t.TempDir()}
	if _, err := p.FetchLimits(context.Background()); !errors.Is(err, errUsageSpent) {
		t.Fatalf("first run: %v", err)
	}
	os.Remove(record)
	if got, err := p.FetchLimits(context.Background()); got != nil || err != nil {
		t.Fatalf("after a model turn: %+v, %v", got, err)
	}
	if _, err := os.Stat(record); !os.IsNotExist(err) {
		t.Fatal("claude ran again after a model turn")
	}
	for _, q := range []*Provider{{Path: script}, {Path: filepath.Join(t.TempDir(), "none"), UsageProbeDir: t.TempDir()}} {
		if got, err := q.FetchLimits(context.Background()); got != nil || err != nil {
			t.Fatalf("%+v: %+v, %v", q, got, err)
		}
	}
}
