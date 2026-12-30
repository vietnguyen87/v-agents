package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/agent/hookclient"
)

func TestLaunchRegistersHooksAndKeepsPermissions(t *testing.T) {
	p := &Provider{Path: "claude", PermissionMode: "default"}
	l, err := p.Launch(agent.LaunchRequest{TaskID: "t", Prompt: "do it", Mode: agent.ModeInteractive, TaskDir: "/tmp/x",
		ApprovalTimeout: time.Minute, HookCommand: func(ev string) string { return "hostd hook --event " + ev }})
	if err != nil {
		t.Fatal(err)
	}
	if slices.Contains(l.Argv, "--dangerously-skip-permissions") || slices.Contains(l.Argv, "--permission-mode") {
		t.Fatalf("default launch must not alter Claude's permission mode: %v", l.Argv)
	}
	if !slices.Contains(l.Argv, "--session-id") || l.ProviderSessionID == "" || l.Argv[len(l.Argv)-1] != "do it" {
		t.Fatalf("argv = %v", l.Argv)
	}
	// The fullscreen renderer would leave tmux without scrollback for the web Terminal.
	if l.Env["CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN"] != "1" {
		t.Fatalf("env = %v", l.Env)
	}
	var settings struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
				Timeout int    `json:"timeout"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(l.Files["claude-settings.json"], &settings); err != nil {
		t.Fatal(err)
	}
	for _, ev := range []string{"SessionStart", "Notification", "PermissionRequest", "PostToolUse", "PostToolUseFailure", "Stop", "StopFailure", "SessionEnd"} {
		if len(settings.Hooks[ev]) == 0 || !strings.HasSuffix(settings.Hooks[ev][0].Hooks[0].Command, ev) {
			t.Fatalf("hook %s not registered", ev)
		}
	}
	if settings.Hooks["PermissionRequest"][0].Hooks[0].Timeout <= 60 {
		t.Fatal("permission hook timeout must exceed the approval window")
	}

	r, _ := p.Launch(agent.LaunchRequest{ResumeSessionID: "abc", Mode: agent.ModeHeadless, TaskDir: "/tmp/x", HookCommand: func(string) string { return "x" }})
	if !slices.Contains(r.Argv, "--resume") || !slices.Contains(r.Argv, "stream-json") || r.ProviderSessionID != "abc" {
		t.Fatalf("resume/headless argv = %v", r.Argv)
	}
}

func TestUsageFromHeadlessResult(t *testing.T) {
	log := filepath.Join(t.TempDir(), "s.jsonl")
	os.WriteFile(log, []byte(`{"type":"system","subtype":"init"}
noise line
{"type":"result","total_cost_usd":0.0123,"usage":{"input_tokens":10,"output_tokens":20,"cache_read_input_tokens":5}}
`), 0o600)
	u, err := (&Provider{}).Usage(agent.UsageSource{LogPath: log})
	if err != nil || u == nil || u.InputTokens != 10 || u.OutputTokens != 20 || u.CacheReadTokens != 5 || u.CostUSD == nil || *u.CostUSD != 0.0123 {
		t.Fatalf("usage = %+v, %v", u, err)
	}
}

// claudeHome points HOME at a temp dir and returns its ~/.claude/projects/<dir>.
func claudeHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	dir := filepath.Join(home, ".claude", "projects", "-w-app")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

// Transcript usage is split by message.model: a streamed message repeats its id and only
// its latest line counts; `<synthetic>` messages are not a model and are left out; the
// totals are the sums of the split, ordered by model name.
func TestTranscriptUsageByModel(t *testing.T) {
	path := filepath.Join(claudeHome(t), "sess-1.jsonl")
	os.WriteFile(path, []byte(`{"type":"user","message":{"content":"hi"}}
{"type":"assistant","message":{"id":"m1","model":"claude-opus-5-5","usage":{"input_tokens":1,"output_tokens":5}}}
{"type":"assistant","message":{"id":"m1","model":"claude-opus-5-5","usage":{"input_tokens":2,"output_tokens":10,"cache_read_input_tokens":100,"cache_creation_input_tokens":20}}}
{"type":"assistant","message":{"id":"m2","model":"claude-sonnet-5-5","usage":{"input_tokens":3,"output_tokens":7,"cache_read_input_tokens":50}}}
{"type":"assistant","message":{"id":"m3","model":"claude-opus-5-5","usage":{"input_tokens":1,"output_tokens":1}}}
{"type":"assistant","message":{"id":"m4","model":"<synthetic>","usage":{"input_tokens":9,"output_tokens":9}}}
`), 0o600)
	u, err := (&Provider{}).Usage(agent.UsageSource{TranscriptPath: path})
	if err != nil || u == nil {
		t.Fatalf("usage = %+v, %v", u, err)
	}
	want := []agent.ModelUsage{
		{Model: "claude-opus-5-5", InputTokens: 3, OutputTokens: 11, CacheReadTokens: 100, CacheCreationTokens: 20},
		{Model: "claude-sonnet-5-5", InputTokens: 3, OutputTokens: 7, CacheReadTokens: 50},
	}
	if !slices.Equal(u.ByModel, want) {
		t.Errorf("by model = %+v\nwant       %+v", u.ByModel, want)
	}
	if u.InputTokens != 6 || u.OutputTokens != 18 || u.CacheReadTokens != 150 || u.CacheCreationTokens != 20 || u.CostUSD != nil {
		t.Errorf("totals = %+v, want the sums of the split and no cost", u)
	}
	if u.SourceFile != "sess-1.jsonl" {
		t.Errorf("source file = %q, want the transcript's name (its counts are cumulative)", u.SourceFile)
	}
}

// A session's transcript is found by its id under ~/.claude/projects; an id that could
// name another path, or one with no file, finds nothing.
func TestTranscriptFor(t *testing.T) {
	dir := claudeHome(t)
	want := filepath.Join(dir, "0f1e2d3c-aaaa-4bbb-8ccc-123456789abc.jsonl")
	os.WriteFile(want, []byte("{}\n"), 0o600)
	p := &Provider{}
	if got, ok := p.TranscriptFor("0f1e2d3c-aaaa-4bbb-8ccc-123456789abc"); !ok || got != want {
		t.Fatalf("TranscriptFor = %q %v, want %q", got, ok, want)
	}
	for _, id := range []string{"", "missing-id", "../-w-app/0f1e2d3c-aaaa-4bbb-8ccc-123456789abc", "*", "0f1e2d3c-aaaa-4bbb-8ccc-12345678*"} {
		if got, ok := p.TranscriptFor(id); ok {
			t.Errorf("TranscriptFor(%q) = %q, want nothing", id, got)
		}
	}
}

func TestTranscriptOutsideClaudeDirRejected(t *testing.T) {
	f := filepath.Join(t.TempDir(), "evil.jsonl")
	os.WriteFile(f, []byte(`{}`), 0o600)
	if _, err := (&Provider{}).Usage(agent.UsageSource{TranscriptPath: f}); err == nil {
		t.Fatal("transcript outside ~/.claude accepted")
	}
}

// writeFile creates path's parent folders and writes body to it.
func writeFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

// usageLine is one transcript line of an assistant message with input and output tokens.
func usageLine(id, model string, in, out int64) string {
	return assistantLine("2026-12-27T10:00:00Z", id, model, in, out, 0, 0) + "\n"
}

// transcriptUsageOf reads the usage of the transcript at path and fails on an error.
func transcriptUsageOf(t *testing.T, path string) *agent.Usage {
	t.Helper()
	u, err := (&Provider{}).Usage(agent.UsageSource{TranscriptPath: path})
	if err != nil || u == nil {
		t.Fatalf("usage = %+v, %v", u, err)
	}
	return u
}

// Only <session>/subagents/ holds subagent transcripts; other .jsonl files in the session's
// folder (tool results, anything Claude Code adds later) are not the session's tokens.
func TestTranscriptUsageReadsOnlyTheSubagentsFolder(t *testing.T) {
	dir := claudeHome(t)
	path := filepath.Join(dir, "sess-1.jsonl")
	writeFile(t, path, usageLine("m1", "claude-opus-5-5", 1, 10))
	writeFile(t, filepath.Join(dir, "sess-1", "tool-results", "x.jsonl"), usageLine("x1", "claude-opus-5-5", 100, 100))
	writeFile(t, filepath.Join(dir, "sess-1", "workflows", "y.jsonl"), usageLine("y1", "claude-opus-5-5", 100, 100))
	if err := os.MkdirAll(filepath.Join(dir, "sess-1", "subagents"), 0o755); err != nil {
		t.Fatal(err)
	}
	u := transcriptUsageOf(t, path)
	if u.InputTokens != 1 || u.OutputTokens != 10 || len(u.ByModel) != 1 {
		t.Fatalf("usage = %+v, want the session transcript alone", u)
	}
}

// A session's tokens include the transcripts of the subagents it started, workflow agents
// in deeper folders too; the subagents' meta files are not transcripts. The rows stay keyed
// on the session transcript, since a resume appends to it.
func TestTranscriptUsageIncludesSubagents(t *testing.T) {
	dir := claudeHome(t)
	path := filepath.Join(dir, "sess-1.jsonl")
	writeFile(t, path, usageLine("m1", "claude-opus-5-5", 2, 10)+usageLine("m2", "claude-sonnet-5-5", 3, 7))
	sub := filepath.Join(dir, "sess-1", "subagents")
	writeFile(t, filepath.Join(sub, "agent-a1.jsonl"), usageLine("a1", "claude-opus-5-5", 5, 50))
	writeFile(t, filepath.Join(sub, "agent-a1.meta.json"), `{"usage":{"input_tokens":999,"output_tokens":999}}`)
	writeFile(t, filepath.Join(sub, "workflows", "wf_1", "agent-b2.jsonl"), usageLine("b1", "claude-haiku-5-5", 4, 40))

	u := transcriptUsageOf(t, path)
	want := []agent.ModelUsage{
		{Model: "claude-haiku-5-5", InputTokens: 4, OutputTokens: 40},
		{Model: "claude-opus-5-5", InputTokens: 7, OutputTokens: 60},
		{Model: "claude-sonnet-5-5", InputTokens: 3, OutputTokens: 7},
	}
	if !slices.Equal(u.ByModel, want) {
		t.Errorf("by model = %+v\nwant       %+v", u.ByModel, want)
	}
	if u.InputTokens != 14 || u.OutputTokens != 107 || u.CostUSD != nil {
		t.Errorf("totals = %+v, want the sums of the split and no cost", u)
	}
	if u.SourceFile != "sess-1.jsonl" {
		t.Errorf("source file = %q, want the session transcript's name", u.SourceFile)
	}
}

// A message id found in the session transcript and in a subagent's counts once.
func TestTranscriptUsageCountsAMessageSharedWithASubagentOnce(t *testing.T) {
	dir := claudeHome(t)
	path := filepath.Join(dir, "sess-1.jsonl")
	writeFile(t, path, usageLine("m1", "claude-opus-5-5", 2, 10))
	writeFile(t, filepath.Join(dir, "sess-1", "subagents", "agent-a1.jsonl"),
		usageLine("m1", "claude-opus-5-5", 2, 10)+usageLine("a1", "claude-opus-5-5", 1, 1))
	u := transcriptUsageOf(t, path)
	if u.InputTokens != 3 || u.OutputTokens != 11 {
		t.Fatalf("usage = %+v, want m1 once plus a1", u)
	}
}

// Subagent transcripts pass the same check as the session's: a session folder, or a file in
// it, that resolves outside ~/.claude is left out and the session's own numbers stay.
func TestSubagentTranscriptOutsideClaudeDirLeftOut(t *testing.T) {
	dir := claudeHome(t)
	outside := t.TempDir()
	writeFile(t, filepath.Join(outside, "subagents", "agent-x.jsonl"), usageLine("x1", "claude-opus-5-5", 100, 100))

	path1 := filepath.Join(dir, "sess-1.jsonl")
	writeFile(t, path1, usageLine("m1", "claude-opus-5-5", 1, 10))
	if err := os.Symlink(outside, filepath.Join(dir, "sess-1")); err != nil {
		t.Fatal(err)
	}
	path2 := filepath.Join(dir, "sess-2.jsonl")
	writeFile(t, path2, usageLine("m2", "claude-opus-5-5", 1, 10))
	if err := os.MkdirAll(filepath.Join(dir, "sess-2", "subagents"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "subagents", "agent-x.jsonl"), filepath.Join(dir, "sess-2", "subagents", "agent-y.jsonl")); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{path1, path2} {
		if u := transcriptUsageOf(t, path); u.InputTokens != 1 || u.OutputTokens != 10 {
			t.Errorf("%s: usage = %+v, want the session transcript alone", filepath.Base(path), u)
		}
	}
}

// A subagent transcript that cannot be read is left out; the rest of the session counts.
func TestUnreadableSubagentTranscriptLeftOut(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root reads files without permission")
	}
	dir := claudeHome(t)
	path := filepath.Join(dir, "sess-1.jsonl")
	writeFile(t, path, usageLine("m1", "claude-opus-5-5", 1, 10))
	sub := filepath.Join(dir, "sess-1", "subagents")
	writeFile(t, filepath.Join(sub, "agent-a1.jsonl"), usageLine("a1", "claude-opus-5-5", 2, 20))
	locked := filepath.Join(sub, "agent-a2.jsonl")
	writeFile(t, locked, usageLine("a2", "claude-opus-5-5", 100, 100))
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	if u := transcriptUsageOf(t, path); u.InputTokens != 3 || u.OutputTokens != 30 {
		t.Fatalf("usage = %+v, want the session plus the readable subagent", u)
	}
}

func TestPermissionHookOutput(t *testing.T) {
	if hookclient.PermissionOutput(hookclient.Decision{}) != nil {
		t.Fatal("no decision must produce no output (Claude shows its own prompt)")
	}
	var out struct {
		HookSpecificOutput struct {
			HookEventName string `json:"hookEventName"`
			Decision      struct {
				Behavior string `json:"behavior"`
				Message  string `json:"message"`
			} `json:"decision"`
		} `json:"hookSpecificOutput"`
	}
	json.Unmarshal(hookclient.PermissionOutput(hookclient.Decision{Decision: "allow"}), &out)
	if out.HookSpecificOutput.HookEventName != "PermissionRequest" || out.HookSpecificOutput.Decision.Behavior != "allow" {
		t.Fatalf("allow output = %+v", out)
	}
	json.Unmarshal(hookclient.PermissionOutput(hookclient.Decision{Decision: "deny"}), &out)
	if out.HookSpecificOutput.HookEventName != "PermissionRequest" || out.HookSpecificOutput.Decision.Behavior != "deny" || out.HookSpecificOutput.Decision.Message == "" {
		t.Fatalf("deny output = %+v", out)
	}
}

func TestDetectPromptRecognisesWorkspaceTrust(t *testing.T) {
	p := &Provider{}
	screen := " Do you trust the files in this folder?\n ❯ 1. Yes, I trust this folder\n   2. No, exit"
	if got, ok := p.DetectPrompt(screen); !ok || got.Kind != "claude_folder_trust" || got.Label == "" {
		t.Fatalf("workspace-trust screen not detected: %+v %v", got, ok)
	}
	if _, ok := p.DetectPrompt("⏺ Running tests…"); ok {
		t.Fatal("ordinary output detected as a prompt")
	}
}

// A model and an effort reach Claude as --model and --effort, each value one argv element
// (never a shell word), on a new session and on a resume.
func TestLaunchPassesModelAndEffort(t *testing.T) {
	p := &Provider{Path: "claude", PermissionMode: "acceptEdits"}
	hook := func(string) string { return "x" }
	const model = `my"model;rm` // a quote and a semicolon stay literal
	l, err := p.Launch(agent.LaunchRequest{Prompt: "go", Mode: agent.ModeInteractive, TaskDir: "/tmp/x",
		Model: model, Effort: "high", HookCommand: hook})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"claude", "--session-id", l.ProviderSessionID, "--settings", "/tmp/x/claude-settings.json",
		"--permission-mode", "acceptEdits", "--model", model, "--effort", "high", "--", "go"}
	if !slices.Equal(l.Argv, want) {
		t.Fatalf("argv = %q\nwant   %q", l.Argv, want)
	}

	r, _ := p.Launch(agent.LaunchRequest{ResumeSessionID: "abc", Mode: agent.ModeHeadless, TaskDir: "/tmp/x",
		Model: "opus", Effort: "max", HookCommand: hook})
	want = []string{"claude", "-p", "--output-format", "stream-json", "--verbose", "--resume", "abc",
		"--settings", "/tmp/x/claude-settings.json", "--permission-mode", "acceptEdits", "--model", "opus", "--effort", "max"}
	if !slices.Equal(r.Argv, want) {
		t.Fatalf("resume argv = %q\nwant          %q", r.Argv, want)
	}

	d, _ := p.Launch(agent.LaunchRequest{Prompt: "go", Mode: agent.ModeInteractive, TaskDir: "/tmp/x", HookCommand: hook})
	if slices.Contains(d.Argv, "--model") || slices.Contains(d.Argv, "--effort") {
		t.Fatalf("without a choice the agent keeps its defaults: %q", d.Argv)
	}
}

// A hostd task's settings run hostd's status line command, which reports plan limits and
// passes the owner's own line through; without one the settings name no status line.
func TestLaunchSetsTheStatusLine(t *testing.T) {
	read := func(cmd string) map[string]any {
		l, err := (&Provider{Path: "claude"}).Launch(agent.LaunchRequest{TaskID: "t", Mode: agent.ModeInteractive, TaskDir: "/tmp/x",
			HookCommand: func(ev string) string { return "hostd hook --event " + ev }, StatusLineCommand: cmd})
		if err != nil {
			t.Fatal(err)
		}
		var s map[string]any
		if err := json.Unmarshal(l.Files["claude-settings.json"], &s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	want := `'/opt/hostd' statusline --run 'node ~/.claude/statusline.cjs'`
	sl, _ := read(want)["statusLine"].(map[string]any)
	if sl["type"] != "command" || sl["command"] != want {
		t.Fatalf("statusLine = %v", sl)
	}
	if _, ok := read("")["statusLine"]; ok {
		t.Fatal("a status line without a command")
	}
}
