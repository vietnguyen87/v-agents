// Package codex adapts the OpenAI Codex CLI.
//
// Not verified on this host (Codex CLI not installed when this adapter was written).
// The command shapes follow Codex CLI's documented non-interactive mode
// (`codex exec --json`, `codex exec resume <id>`) and must be checked against the
// installed version before relying on them. Codex exposes no programmatic approval
// interface here, so approvals are answered in the terminal (interactive mode).
package codex

import (
	"strings"

	"personal-ai-workspace/internal/agent"
)

type Provider struct{ Path string }

func (p *Provider) ID() string { return "codex" }

func (p *Provider) Capabilities() agent.Capabilities {
	return agent.Capabilities{
		Provider: "codex", DisplayName: "OpenAI Codex CLI",
		Modes:                []string{agent.ModeInteractive, agent.ModeHeadless},
		Resume:               true,
		StructuredEvents:     true,
		ProgrammaticApproval: false,
		TerminalApproval:     true,
		UsageTokens:          true,
		UsageCost:            false,
		Notes: []string{
			"Unverified: Codex CLI was not installed on the build host; check flags against your version.",
			"Headless runs use `codex exec --json`; the thread id and token usage are read from its JSON lines.",
			"No programmatic approval: answer Codex prompts in the terminal (interactive mode).",
			"Codex reports no cost, so none is estimated.",
		},
	}
}

func (p *Provider) Detect() (bool, string) { return agent.DetectBinary(p.Path) }

func (p *Provider) Launch(req agent.LaunchRequest) (agent.Launch, error) {
	argv := []string{p.Path}
	headless := req.Mode == agent.ModeHeadless
	if headless {
		argv = append(argv, "exec")
		if req.ResumeSessionID != "" {
			argv = append(argv, "resume", req.ResumeSessionID)
		}
		argv = append(argv, "--json")
	} else if req.ResumeSessionID != "" {
		argv = append(argv, "resume", req.ResumeSessionID)
	}
	if strings.TrimSpace(req.Prompt) != "" {
		argv = append(argv, req.Prompt)
	}
	return agent.Launch{Argv: argv, Headless: headless}, nil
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

func (p *Provider) Usage(src agent.UsageSource) (*agent.Usage, error) {
	if src.LogPath == "" {
		return nil, nil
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
		res.InputTokens += agent.Num(u, "input_tokens")
		res.CacheReadTokens += agent.Num(u, "cached_input_tokens")
		res.OutputTokens += agent.Num(u, "output_tokens")
	})
	return res, err
}
