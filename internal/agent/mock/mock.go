// Package mock is a deterministic stand-in agent for automated tests and the
// self-test. It runs as a real process in a real tmux session and reports through
// the same hook protocol as the Claude Code adapter. It never calls an AI service.
//
// The scenario is chosen by a "scenario:<name>" word in the task prompt:
//
//	approve (default)  asks permission for a risky command, then finishes
//	quick              prints and exits 0
//	fail               prints and exits 3
//	long               runs for 30 seconds (concurrency and recovery tests)
//	idle               finishes a turn, then waits for terminal input
//	startup            waits at a startup prompt before any hook (like Codex's trust
//	                   screens), then clears the screen and finishes
//	write_files        writes the files named by "files:a,b/c" (paths relative to its
//	                   working directory), then waits for input like idle
//	approve_long       asks permission for a command whose tail is pushed out of view
//	                   by spaces, then for one too long to store whole, then finishes
//	question           asks Claude-style AskUserQuestion questions (Questions), prints the
//	                   answers it receives, then finishes
//	checks             reports three Bash check runs like Claude Code's hooks (CheckRuns:
//	                   a passing test, a failing build, a piped vet), then waits like idle
package mock

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/agent/hookclient"
)

type Provider struct{ HostdPath string }

func (p *Provider) ID() string { return "mock" }

func (p *Provider) Capabilities() agent.Capabilities {
	return agent.Capabilities{
		Provider: "mock", DisplayName: "Mock agent (tests only)",
		Modes:                []string{agent.ModeInteractive, agent.ModeHeadless},
		Resume:               false,
		StructuredEvents:     true,
		ProgrammaticApproval: true,
		TerminalApproval:     false,
		// Accepted so tests can choose them; the mock ignores both.
		Model:   true,
		Efforts: []string{"low", "high"},
		Notes:   []string{"Deterministic test agent. Never contacts an AI service and reports no usage. It accepts a model and an effort and ignores them."},
	}
}

func (p *Provider) Detect() (bool, string) {
	if _, err := os.Stat(p.HostdPath); err != nil {
		return false, "hostd binary not found"
	}
	return true, "built-in"
}

var (
	scenarioRe = regexp.MustCompile(`scenario:([a-z_]+)`)
	filesRe    = regexp.MustCompile(`files:([A-Za-z0-9._/,-]+)`)
)

// Files extracts the "files:a,b" list of the write_files scenario from a prompt.
func Files(prompt string) string {
	if m := filesRe.FindStringSubmatch(prompt); m != nil {
		return m[1]
	}
	return ""
}

// Scenario extracts the scenario name from a prompt.
func Scenario(prompt string) string {
	if m := scenarioRe.FindStringSubmatch(prompt); m != nil {
		return m[1]
	}
	return "approve"
}

func (p *Provider) Launch(req agent.LaunchRequest) (agent.Launch, error) {
	sid := "mock-" + req.TaskID
	return agent.Launch{
		Argv:              []string{p.HostdPath, "mock-agent", "--scenario", Scenario(req.Prompt), "--session", sid, "--files", Files(req.Prompt)},
		Headless:          req.Mode == agent.ModeHeadless,
		ProviderSessionID: sid,
	}, nil
}

// Usage reports a fixed reading for headless runs only, so the phone app's agent cards have
// something to draw in the sandbox: tokens on one model and two plan-limit windows, the short
// one current and the weekly one past its reset (stale). Interactive mock tasks report none,
// as before. These are test numbers, never shown for a real agent.
func (p *Provider) Usage(src agent.UsageSource) (*agent.Usage, error) {
	if src.LogPath == "" {
		return nil, nil
	}
	return MockUsage(time.Now().UTC()), nil
}

// MockUsage is the reading Usage reports at now.
func MockUsage(now time.Time) *agent.Usage {
	return &agent.Usage{
		InputTokens: 1200, OutputTokens: 42000, CacheReadTokens: 90000, CacheCreationTokens: 3000, Source: "mock",
		ByModel: []agent.ModelUsage{{Model: "mock-1", InputTokens: 1200, OutputTokens: 42000, CacheReadTokens: 90000, CacheCreationTokens: 3000}},
		Limits: []agent.Limit{
			{Window: "primary", UsedPercent: 12, WindowMinutes: 300, ResetsAt: now.Add(2*time.Hour + 14*time.Minute), ObservedAt: now},
			{Window: "secondary", UsedPercent: 40, WindowMinutes: 10080, ResetsAt: now.Add(-time.Hour), ObservedAt: now.Add(-2 * time.Hour)},
		},
	}
}

// HookCommandRun reads Bash runs from the mock's Claude-shaped hook payloads.
func (p *Provider) HookCommandRun(hookEvent string, payload map[string]any) (agent.CommandRun, bool) {
	return agent.BashRunFromHook(hookEvent, payload)
}

// CheckRun is one hook the "checks" scenario sends.
type CheckRun struct {
	Event   string
	Command string
	Error   string // PostToolUseFailure error text
}

// CheckRuns are the runs of the "checks" scenario: pass, fail with output, and unknown.
var CheckRuns = []CheckRun{
	{Event: "PostToolUse", Command: "cd . && go test ./..."},
	{Event: "PostToolUseFailure", Command: "go build ./...", Error: "Exit code 1\n./main.go:12:2: undefined: foo"},
	{Event: "PostToolUse", Command: "go vet ./... | tail -3"},
}

// IdleQuestion is the final reply the "idle" scenario reports when its first turn ends.
const IdleQuestion = "The analysis is done.\nShould I continue with the cleanup?"

// Questions is the AskUserQuestion input of the "question" scenario: one single-select and
// one multi-select question, shaped like Claude Code's.
func Questions() map[string]any {
	return map[string]any{"questions": []any{
		map[string]any{"question": "Which database should the task use?", "header": "Database", "multiSelect": false,
			"options": []any{map[string]any{"label": "SQLite", "description": "Single file"}, map[string]any{"label": "Postgres", "description": "Server"}}},
		map[string]any{"question": "Which checks should run?", "header": "Checks", "multiSelect": true,
			"options": []any{map[string]any{"label": "Unit", "description": "go test"}, map[string]any{"label": "Lint", "description": "go vet"}}},
	}}
}

// startupMarker is the text of the mock's startup prompt (scenario "startup").
const startupMarker = "Startup check: press Enter to continue"

// DetectPrompt reports the mock's startup prompt.
func (p *Provider) DetectPrompt(screen string) (agent.TerminalPrompt, bool) {
	if strings.Contains(screen, startupMarker) {
		return agent.TerminalPrompt{Kind: "mock_startup", Label: "Mock agent startup check"}, true
	}
	return agent.TerminalPrompt{}, false
}

// LongCommand hides its tail behind a run of spaces (about 560 bytes); CutCommand is
// longer than an approval stores whole. Used by the approve_long scenario.
var (
	LongCommand = "gh api repos/o/r --verb" + strings.Repeat(" ", 500) + "; python3 -c 'print(1)'"
	CutCommand  = "echo " + strings.Repeat("x", 9000)
)

// Run is the mock agent process body (`hostd mock-agent`).
func Run(scenario, sessionID, files string) int {
	c, err := hookclient.FromEnv()
	if err != nil {
		fmt.Fprintln(os.Stderr, "mock-agent:", err)
		return 2
	}
	send := func(event string, payload map[string]any, wait time.Duration) hookclient.Decision {
		payload["session_id"] = sessionID
		payload["hook_event_name"] = event
		raw, _ := json.Marshal(payload)
		d, err := c.Send("mock", event, raw, wait)
		if err != nil {
			fmt.Println("[mock] hook", event, "failed:", err)
		}
		return d
	}
	say := func(s string) { fmt.Println("[mock] " + s) }

	if scenario == "startup" {
		// Like a TUI trust screen: no hook runs until the user answers, then the screen
		// is redrawn. The pause lets the daemon see the cleared screen before the first hook.
		fmt.Println(startupMarker)
		bufio.NewReader(os.Stdin).ReadString('\n')
		fmt.Print("\033[2J\033[H")
		time.Sleep(5 * time.Second)
	}
	send("SessionStart", map[string]any{}, 5*time.Second)
	say("starting scenario " + scenario)
	switch scenario {
	case "quick", "startup":
		say("analysing repository… done")
		send("Stop", map[string]any{}, 5*time.Second)
		return 0
	case "fail":
		say("error: simulated failure")
		return 3
	case "long":
		for i := 1; i <= 30; i++ {
			say(fmt.Sprintf("working %d/30", i))
			time.Sleep(time.Second)
		}
		send("Stop", map[string]any{}, 5*time.Second)
		return 0
	case "checks":
		for i, r := range CheckRuns {
			pl := map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": r.Command},
				"tool_use_id": fmt.Sprintf("mock-check-%d", i), "duration_ms": 1200}
			if r.Error != "" {
				pl["error"], pl["is_interrupt"] = r.Error, false
			}
			send(r.Event, pl, 5*time.Second)
			say("ran " + r.Command)
		}
		say("turn finished; waiting for input (type a line)")
		send("Stop", map[string]any{"last_assistant_message": "Checks ran."}, 5*time.Second)
		bufio.NewReader(os.Stdin).ReadString('\n')
		return 0
	case "write_files":
		for _, f := range strings.Split(files, ",") {
			if !filepath.IsLocal(f) { // never outside the working directory
				continue
			}
			err := os.MkdirAll(filepath.Dir(f), 0o755)
			if err == nil {
				err = os.WriteFile(f, []byte("written by the mock agent\n"), 0o644)
			}
			if err != nil {
				say("could not write " + f + ": " + err.Error())
				continue
			}
			say("wrote " + f)
		}
		fallthrough
	case "idle":
		say("turn finished; waiting for input (type a line)")
		send("Stop", map[string]any{"last_assistant_message": IdleQuestion}, 5*time.Second)
		line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
		send("UserPromptSubmit", map[string]any{"prompt": strings.TrimSpace(line)}, 5*time.Second)
		say("received: " + strings.TrimSpace(line))
		send("Stop", map[string]any{"last_assistant_message": "Received: " + strings.TrimSpace(line)}, 5*time.Second)
		return 0
	case "approve_long":
		for _, cmd := range []string{LongCommand, CutCommand} {
			d := send("PermissionRequest", map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": cmd}}, 10*time.Minute)
			say(fmt.Sprintf("decision for a %d-byte command: %q", len(cmd), d.Decision))
		}
		send("Stop", map[string]any{}, 5*time.Second)
		return 0
	case "question":
		d := send("PermissionRequest", map[string]any{"tool_name": "AskUserQuestion", "tool_input": Questions()}, 10*time.Minute)
		if d.Decision != "allow" || d.UpdatedInput == nil {
			say(fmt.Sprintf("no answer received (decision %q)", d.Decision))
		} else {
			raw, _ := json.Marshal(d.UpdatedInput["answers"])
			say("answers received: " + string(raw))
			// Like Claude: the tool ran with the answers added to its input.
			send("PostToolUse", map[string]any{"tool_name": "AskUserQuestion", "tool_input": d.UpdatedInput}, 5*time.Second)
		}
		send("Stop", map[string]any{}, 5*time.Second)
		return 0
	default: // approve
		say("planning cleanup of build artifacts")
		d := send("PermissionRequest", map[string]any{
			"tool_name":  "Bash",
			"tool_input": map[string]any{"command": "rm -rf ./build", "description": "Remove build output"},
		}, 10*time.Minute)
		switch d.Decision {
		case "allow":
			say("permission granted; (simulated) removed ./build")
		case "deny":
			say("permission denied: " + d.Message)
		default:
			say("no decision received; skipping the risky step")
		}
		send("Stop", map[string]any{}, 5*time.Second)
		say("done")
		return 0
	}
}
