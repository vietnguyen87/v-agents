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
	for _, ev := range []string{"SessionStart", "Notification", "PermissionRequest", "PostToolUse", "PostToolUseFailure", "Stop", "SessionEnd"} {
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

func TestTranscriptOutsideClaudeDirRejected(t *testing.T) {
	f := filepath.Join(t.TempDir(), "evil.jsonl")
	os.WriteFile(f, []byte(`{}`), 0o600)
	if _, err := (&Provider{}).Usage(agent.UsageSource{TranscriptPath: f}); err == nil {
		t.Fatal("transcript outside ~/.claude accepted")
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
