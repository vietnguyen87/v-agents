// Package claude adapts Claude Code. It uses Claude Code's own interfaces only:
// --session-id/--resume for session identity, --settings to register hooks
// (SessionStart, UserPromptSubmit, Notification, PermissionRequest, PostToolUse,
// PostToolUseFailure, Stop, SessionEnd) that report structured events to the daemon, and stream-json output in headless
// mode. Claude Code's permission system stays in charge: a PermissionRequest hook
// may answer allow/deny on the user's behalf (and answer AskUserQuestion with an
// updated input), while Claude shows its normal prompt in the terminal at the same
// time. Whichever side answers first wins; a later hook answer is ignored.
package claude

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/google/uuid"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/agent/clibin"
)

// Efforts are the levels `claude --help` lists for --effort (Claude Code 2.1.334).
var Efforts = []string{"low", "medium", "high", "xhigh", "max"}

type Provider struct {
	Path           string
	PermissionMode string // passed through; "default" or "" keeps Claude's defaults
	// StatusLineFile is where `hostd statusline --limits-file` writes the plan limits of Claude
	// sessions hostd did not start; LocalLimits reads it. "": not read.
	StatusLineFile string
	// UsageProbeDir is the empty working directory FetchLimits runs `claude -p /usage` in.
	// "": FetchLimits does nothing.
	UsageProbeDir string

	usageSpent atomic.Bool // set when /usage ran a model turn: no further fetch
}

func (p *Provider) ID() string { return "claude" }

func (p *Provider) Capabilities() agent.Capabilities {
	return agent.Capabilities{
		Provider: "claude", DisplayName: "Claude Code",
		Modes:                []string{agent.ModeInteractive, agent.ModeHeadless},
		Resume:               true,
		StructuredEvents:     true,
		ProgrammaticApproval: true,
		TerminalApproval:     true,
		UsageTokens:          true,
		UsageCost:            true,
		Model:                true,
		Efforts:              Efforts,
		Notes: []string{
			"Structured events come from Claude Code hooks registered per task with --settings.",
			"Approvals and questions use the PermissionRequest hook; Claude's own prompt stays answerable in the terminal meanwhile, and the first answer wins.",
			"Token usage is read from the session transcript; cost is only reported by headless (stream-json) runs.",
		},
	}
}

func (p *Provider) Detect() (bool, string) { return clibin.Detect(p.Path) }

// DetectPrompt reports Claude's workspace-trust screen (first run in a new folder, such as
// a fresh worktree). It appears before hooks load, so no hook can report it.
func (p *Provider) DetectPrompt(screen string) (agent.TerminalPrompt, bool) {
	if strings.Contains(strings.ToLower(screen), "yes, i trust this folder") {
		return agent.TerminalPrompt{Kind: "claude_folder_trust", Label: "Claude Code asks whether to trust this folder"}, true
	}
	return agent.TerminalPrompt{}, false
}

type hookEntry struct {
	Type    string `json:"type"`
	Command string `json:"command"`
	Timeout int    `json:"timeout,omitempty"`
}

type hookMatcher struct {
	Matcher string      `json:"matcher,omitempty"`
	Hooks   []hookEntry `json:"hooks"`
}

// hookEvents are the Claude Code hook events forwarded to the daemon.
// PostToolUseFailure reports commands that exited non-zero (PostToolUse fires on success only).
// StopFailure reports a turn that ended on an API error instead of Stop.
var hookEvents = []string{"SessionStart", "UserPromptSubmit", "Notification", "PermissionRequest", "PostToolUse", "PostToolUseFailure", "Stop", "StopFailure", "SessionEnd"}

// HookCommandRun reads a finished Bash command from a PostToolUse or PostToolUseFailure payload.
func (p *Provider) HookCommandRun(hookEvent string, payload map[string]any) (agent.CommandRun, bool) {
	return agent.BashRunFromHook(hookEvent, payload)
}

func (p *Provider) Launch(req agent.LaunchRequest) (agent.Launch, error) {
	if req.HookCommand == nil {
		return agent.Launch{}, errors.New("hook command builder is required")
	}
	hooks := map[string][]hookMatcher{}
	for _, ev := range hookEvents {
		entry := hookEntry{Type: "command", Command: req.HookCommand(ev), Timeout: 10}
		if ev == "PermissionRequest" {
			// Long enough for the daemon's approval window plus delivery slack.
			entry.Timeout = int(req.ApprovalTimeout.Seconds()) + 15
		}
		m := hookMatcher{Hooks: []hookEntry{entry}}
		if ev == "PermissionRequest" {
			m.Matcher = "*"
		}
		hooks[ev] = []hookMatcher{m}
	}
	conf := map[string]any{"hooks": hooks}
	if req.StatusLineCommand != "" {
		// Replaces the owner's own status line in this session only; hostd's command runs the
		// owner's line itself (agents.claude_statusline_command) after taking the plan limits.
		conf["statusLine"] = map[string]any{"type": "command", "command": req.StatusLineCommand}
	}
	settings, err := json.MarshalIndent(conf, "", "  ")
	if err != nil {
		return agent.Launch{}, err
	}
	settingsPath := filepath.Join(req.TaskDir, "claude-settings.json")

	sessionID := req.ResumeSessionID
	argv := []string{p.Path}
	if req.Mode == agent.ModeHeadless {
		argv = append(argv, "-p", "--output-format", "stream-json", "--verbose")
	}
	if sessionID != "" {
		argv = append(argv, "--resume", sessionID)
	} else {
		sessionID = uuid.NewString()
		argv = append(argv, "--session-id", sessionID)
	}
	argv = append(argv, "--settings", settingsPath)
	if pm := strings.TrimSpace(p.PermissionMode); pm != "" && pm != "default" {
		argv = append(argv, "--permission-mode", pm)
	}
	if req.Model != "" {
		argv = append(argv, "--model", req.Model)
	}
	if req.Effort != "" {
		argv = append(argv, "--effort", req.Effort)
	}
	if strings.TrimSpace(req.Prompt) != "" {
		argv = append(argv, "--", req.Prompt)
	}
	return agent.Launch{
		Argv: argv,
		// Claude's fullscreen renderer draws on the alternate screen, where tmux keeps no
		// scrollback, so the web Terminal could only show the last screenful. The classic
		// renderer writes into normal history, which capture-pane can return.
		Env:               map[string]string{"CLAUDE_CODE_DISABLE_ALTERNATE_SCREEN": "1"},
		Headless:          req.Mode == agent.ModeHeadless,
		Files:             map[string][]byte{"claude-settings.json": settings},
		ProviderSessionID: sessionID,
	}, nil
}

// Usage prefers the headless result line (tokens + cost) and otherwise sums the
// per-message usage recorded in Claude's transcript and in the transcripts of the subagents
// that session started (tokens only).
func (p *Provider) Usage(src agent.UsageSource) (*agent.Usage, error) {
	if src.LogPath != "" {
		if u := resultUsage(src.LogPath); u != nil {
			return u, nil
		}
	}
	if src.TranscriptPath != "" {
		if err := validTranscript(src.TranscriptPath); err != nil {
			return nil, err
		}
		return transcriptUsage(src.TranscriptPath)
	}
	return nil, nil
}

func resultUsage(path string) *agent.Usage {
	var out *agent.Usage
	_ = agent.ScanJSONLines(path, func(m map[string]any) {
		if agent.Str(m, "type") != "result" {
			return
		}
		u := agent.Obj(m, "usage")
		res := &agent.Usage{
			InputTokens:         agent.Num(u, "input_tokens"),
			OutputTokens:        agent.Num(u, "output_tokens"),
			CacheReadTokens:     agent.Num(u, "cache_read_input_tokens"),
			CacheCreationTokens: agent.Num(u, "cache_creation_input_tokens"),
			Source:              "claude stream-json result",
		}
		if c, ok := m["total_cost_usd"].(float64); ok {
			res.CostUSD = &c
		}
		out = res
	})
	return out
}

// transcriptUsage sums a session's transcript and its subagents' transcripts by model. A
// subagent file that cannot be read is left out; the session's other numbers stay.
func transcriptUsage(path string) (*agent.Usage, error) {
	perMessage := map[string]messageUsage{} // one map across files: a message id counts once
	if err := addTranscriptUsage(perMessage, path); err != nil {
		return nil, err
	}
	for _, f := range subagentTranscripts(path) {
		_ = addTranscriptUsage(perMessage, f)
	}
	if len(perMessage) == 0 {
		return nil, nil
	}
	byModel := map[string]*agent.ModelUsage{}
	for _, mu := range perMessage {
		m := byModel[mu.model]
		if m == nil {
			m = &agent.ModelUsage{Model: mu.model}
			byModel[mu.model] = m
		}
		m.InputTokens += agent.Num(mu.usage, "input_tokens")
		m.OutputTokens += agent.Num(mu.usage, "output_tokens")
		m.CacheReadTokens += agent.Num(mu.usage, "cache_read_input_tokens")
		m.CacheCreationTokens += agent.Num(mu.usage, "cache_creation_input_tokens")
	}
	res := &agent.Usage{Source: "claude transcript", SourceFile: filepath.Base(path)} // a resume appends to the same file
	for _, name := range slices.Sorted(maps.Keys(byModel)) {
		m := *byModel[name]
		res.ByModel = append(res.ByModel, m)
		res.InputTokens += m.InputTokens
		res.OutputTokens += m.OutputTokens
		res.CacheReadTokens += m.CacheReadTokens
		res.CacheCreationTokens += m.CacheCreationTokens
	}
	return res, nil
}

// addTranscriptUsage records the usage of each assistant message in the transcript at path.
func addTranscriptUsage(perMessage map[string]messageUsage, path string) error {
	return agent.ScanJSONLines(path, func(m map[string]any) {
		if agent.Str(m, "type") != "assistant" {
			return
		}
		msg := agent.Obj(m, "message")
		u := agent.Obj(msg, "usage")
		if u == nil {
			return
		}
		id := agent.Str(msg, "id")
		if id == "" {
			id = agent.Str(m, "uuid")
		}
		model := agent.Str(msg, "model")
		if model == syntheticModel {
			return
		}
		perMessage[id] = messageUsage{model, u} // streamed chunks repeat a message id; keep the latest
	})
}

// subagentTranscripts lists the transcripts of the subagents a session started: the .jsonl
// files below <session>/subagents/ (workflow agents sit in deeper folders), the layout of
// Claude Code 2.1.334. Each must pass the same check as the session's transcript, since the
// folder is named after a path from a hook payload.
func subagentTranscripts(path string) []string {
	files, _ := agent.WalkSessionFiles(filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents"),
		func(name string) bool { return strings.HasSuffix(name, ".jsonl") })
	var out []string
	for _, f := range files {
		if validTranscript(f.Path) == nil {
			out = append(out, f.Path)
		}
	}
	return out
}

// syntheticModel marks messages Claude Code writes itself (such as an API error notice);
// they are no model's output.
const syntheticModel = "<synthetic>"

type messageUsage struct {
	model string
	usage map[string]any
}

// sessionIDPattern is the shape of a Claude session id, which names its transcript file.
var sessionIDPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,127}$`)

// TranscriptFor finds the transcript of a session from its id:
// ~/.claude/projects/<project>/<id>.jsonl, when exactly one project holds it.
func (p *Provider) TranscriptFor(providerSessionID string) (string, bool) {
	if !sessionIDPattern.MatchString(providerSessionID) {
		return "", false
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", false
	}
	matches, _ := filepath.Glob(filepath.Join(home, ".claude", "projects", "*", providerSessionID+".jsonl"))
	if len(matches) != 1 {
		return "", false
	}
	return matches[0], true
}

// validTranscript only accepts .jsonl files under ~/.claude, since the path arrives
// from a hook payload.
func validTranscript(path string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	root, _ := filepath.EvalSymlinks(filepath.Join(home, ".claude"))
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return errors.New("transcript not found")
	}
	if root == "" || !strings.HasPrefix(real, root+string(filepath.Separator)) || filepath.Ext(real) != ".jsonl" {
		return errors.New("transcript path outside ~/.claude rejected")
	}
	return nil
}
