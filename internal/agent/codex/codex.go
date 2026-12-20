// Package codex adapts the OpenAI Codex CLI (verified with codex-cli 0.172.0).
//
// Codex has a Claude-compatible hook system: the same event names, the event JSON on
// stdin, and the same PermissionRequest output. Hooks are registered per launch with
// `-c hooks.<Event>=[…]` (the session-flags config layer), so the user's
// ~/.codex/config.toml is never edited by the daemon. Codex asks once
// ("Hooks need review") before it runs hooks it has not seen; the trust it stores is
// keyed by event and hook content, not by folder or task, so one approval in the
// Terminal tab covers every later task as long as the hook command and timeouts stay
// the same. Headless runs use `codex exec --json`.
package codex

import (
	"fmt"
	"strings"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/agent/clibin"
)

// Efforts are the reasoning levels for model_reasoning_effort. `codex --help` lists none;
// these are every supported_reasoning_levels value in the model catalog of codex-cli 0.177.3
// (`codex debug models`). Not every model takes every level: Codex decides per model.
var Efforts = []string{"low", "medium", "high", "xhigh", "max", "ultra", "persistent"}

type Provider struct {
	Path string
	// ApprovalPolicy is passed as `-c approval_policy="…"`; empty keeps the user's own Codex setting.
	ApprovalPolicy string
}

func (p *Provider) ID() string { return "codex" }

func (p *Provider) Capabilities() agent.Capabilities {
	return agent.Capabilities{
		Provider: "codex", DisplayName: "OpenAI Codex CLI",
		Modes:                []string{agent.ModeInteractive, agent.ModeHeadless},
		Resume:               true,
		StructuredEvents:     true,
		ProgrammaticApproval: true,
		TerminalApproval:     true,
		UsageTokens:          true,
		UsageCost:            false,
		Model:                true,
		Efforts:              Efforts,
		Notes: []string{
			"Structured events come from Codex hooks registered per task with -c hooks.<Event>=…; verified with codex-cli 0.172.0.",
			"First Codex task: Codex shows \"Hooks need review\" in the Terminal tab; choose \"Trust all and continue\" once. Codex keeps one trusted entry per hook event, so it asks again after approvals.timeout_seconds or the hostd path changes, or after another hostd build (such as the realagent test) launched Codex. Until then hooks do not run; an interactive task waiting on this screen (or on \"Trust this folder?\") moves to WAITING_FOR_APPROVAL with an Inbox item and alert, while headless runs skip hooks silently.",
			"Approvals (interactive mode; `codex exec` never asks) use the PermissionRequest hook; with no phone answer before the timeout, Codex's own prompt appears in the terminal.",
			"Headless runs use `codex exec --json`; token usage is read from its JSON lines. Interactive runs read token usage, the model and the plan limits from the session's rollout file. Codex reports no cost, so none is estimated.",
		},
	}
}

func (p *Provider) Detect() (bool, string) { return clibin.Detect(p.Path) }

// startupPrompts are Codex screens shown before any hook can run: hook trust ("Hooks need
// review") and per-folder trust ("Trust this folder?"), matched case-insensitively.
var startupPrompts = []struct {
	marker string
	prompt agent.TerminalPrompt
}{
	{"hooks need review", agent.TerminalPrompt{Kind: "codex_hooks_review",
		Label: "Codex asks you to trust hostd's hooks once (choose \"Trust all and continue\")"}},
	{"trust this folder", agent.TerminalPrompt{Kind: "codex_folder_trust",
		Label: "Codex asks whether to trust this folder"}},
}

// DetectPrompt reports a Codex startup screen that waits for the user. Codex runs no hook
// while it shows one, so without this the task would look RUNNING.
func (p *Provider) DetectPrompt(screen string) (agent.TerminalPrompt, bool) {
	low := strings.ToLower(screen)
	for _, s := range startupPrompts {
		if strings.Contains(low, s.marker) {
			return s.prompt, true
		}
	}
	return agent.TerminalPrompt{}, false
}

// hookEvents are the Codex hook events forwarded to the daemon (Codex has no Notification event).
var hookEvents = []string{"SessionStart", "UserPromptSubmit", "PostToolUse", "PermissionRequest", "Stop", "SessionEnd"}

// sessionEndTimeout is the longest SessionEnd hook timeout Codex accepts; larger values are
// clamped with a startup warning.
const sessionEndTimeout = 3

func (p *Provider) Launch(req agent.LaunchRequest) (agent.Launch, error) {
	argv := []string{p.Path}
	// -c is a global option, so it goes before `exec`/`resume`.
	argv = append(argv, hookOverrides(req)...)
	if ap := strings.TrimSpace(p.ApprovalPolicy); ap != "" {
		argv = append(argv, "-c", "approval_policy="+tomlString(ap))
	}
	// Codex has no dedicated effort flag; -c is the way its help names.
	if req.Effort != "" {
		argv = append(argv, "-c", "model_reasoning_effort="+tomlString(req.Effort))
	}
	headless := req.Mode == agent.ModeHeadless
	if headless {
		argv = append(argv, "exec")
		if req.ResumeSessionID != "" {
			argv = append(argv, "resume", req.ResumeSessionID)
		}
		argv = append(argv, "--json")
	} else {
		if req.ResumeSessionID != "" {
			argv = append(argv, "resume", req.ResumeSessionID)
		}
		// Inline mode keeps the conversation in tmux history; on the alternate screen the
		// web Terminal could only show the last screenful.
		argv = append(argv, "--no-alt-screen")
	}
	// -m goes after the subcommand, where codex, codex exec and both resume forms each list
	// it in their own help.
	if req.Model != "" {
		argv = append(argv, "-m", req.Model)
	}
	// "--" keeps a prompt that starts with "-" (a pasted bullet list) from being parsed as
	// an option; codex, codex exec and both resume forms all accept it before [PROMPT].
	if strings.TrimSpace(req.Prompt) != "" {
		argv = append(argv, "--", req.Prompt)
	}
	// A new session's id arrives with its first hook; a resumed one keeps its id.
	return agent.Launch{Argv: argv, Headless: headless, ProviderSessionID: req.ResumeSessionID}, nil
}

// hookOverrides renders one `-c hooks.<Event>=[…]` pair per event. The rendered values
// must stay identical across tasks: Codex re-asks for hook trust whenever they change.
func hookOverrides(req agent.LaunchRequest) []string {
	if req.HookCommand == nil {
		return nil
	}
	var out []string
	for _, ev := range hookEvents {
		timeout := 10
		matcher := ""
		switch ev {
		case "PermissionRequest":
			// Long enough for the daemon's approval window plus delivery slack.
			timeout = int(req.ApprovalTimeout.Seconds()) + 15
			matcher = `matcher="*",`
		case "SessionEnd":
			timeout = sessionEndTimeout
		}
		out = append(out, "-c", fmt.Sprintf(`hooks.%s=[{%shooks=[{type="command",command=%s,timeout=%d}]}]`,
			ev, matcher, tomlString(req.HookCommand(ev)), timeout))
	}
	return out
}

// tomlString quotes s as a TOML basic string.
func tomlString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// SessionIDFromLog extracts the thread id Codex prints when a headless run starts.
func SessionIDFromLog(path string) string {
	id := ""
	_ = agent.ScanJSONLines(path, func(m map[string]any) {
		if id == "" && agent.Str(m, "type") == "thread.started" {
			id = agent.Str(m, "thread_id")
		}
	})
	return id
}

// Usage reads a headless run's JSON lines, else an interactive session's rollout (the
// hooks' transcript_path). Both count input the same way: uncached input only, since
// Codex's input_tokens includes cached_input_tokens.
func (p *Provider) Usage(src agent.UsageSource) (*agent.Usage, error) {
	if src.LogPath == "" {
		if src.TranscriptPath == "" {
			return nil, nil
		}
		return rolloutUsage(src.TranscriptPath)
	}
	var res *agent.Usage
	err := agent.ScanJSONLines(src.LogPath, func(m map[string]any) {
		if agent.Str(m, "type") != "turn.completed" {
			return
		}
		u := agent.Obj(m, "usage")
		if res == nil {
			res = &agent.Usage{Source: "codex exec --json"}
		}
		cached := agent.Num(u, "cached_input_tokens")
		res.InputTokens += max(0, agent.Num(u, "input_tokens")-cached)
		res.CacheReadTokens += cached
		res.OutputTokens += agent.Num(u, "output_tokens")
	})
	return res, err
}
