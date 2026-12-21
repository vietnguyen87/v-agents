package claude

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sync/atomic"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
)

// usageArgs ask Claude Code for the account's plan usage without a model turn (verified with
// Claude Code 2.1.334: 0 turns, 0 tokens, ~4 s). /usage is a local command: Claude Code
// fetches the usage itself, with its own sign-in, and rewrites the cache in ~/.claude.json
// that cacheLimits reads. --no-session-persistence leaves no transcript, --restricted skips
// the user's settings files (so no user hooks or plugins run), --strict-mcp-config starts no
// MCP server.
var usageArgs = []string{"-p", "/usage", "--no-session-persistence", "--restricted", "--strict-mcp-config", "--output-format", "json"}

// usageTimeout bounds one /usage run.
const usageTimeout = 60 * time.Second

// usageResult is the part of the print-mode result line that tells a local command from a
// model turn.
type usageResult struct {
	IsError  bool    `json:"is_error"`
	NumTurns int     `json:"num_turns"`
	CostUSD  float64 `json:"total_cost_usd"`
	Usage    struct {
		Input  int64 `json:"input_tokens"`
		Output int64 `json:"output_tokens"`
	} `json:"usage"`
}

// errUsageSpent stops FetchLimits for good: a Claude Code that sent /usage to the model would
// spend the plan on every refresh.
var errUsageSpent = errors.New("claude /usage ran a model turn; plan-limit refresh is off until hostd restarts")

// FetchLimits runs /usage in UsageProbeDir and then reads the refreshed cache. "" (or no
// claude executable) fetches nothing. Claude Code keeps the cache for a few minutes, so a run
// soon after another may return the same reading.
func (p *Provider) FetchLimits(ctx context.Context) ([]agent.Limit, error) {
	if p.UsageProbeDir == "" || p.usageSpent.Load() {
		return nil, nil
	}
	bin, err := exec.LookPath(p.Path)
	if err != nil {
		return nil, nil
	}
	// One fixed directory: Claude Code remembers each working directory in ~/.claude.json.
	if err := os.MkdirAll(p.UsageProbeDir, 0o700); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, usageTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, usageArgs...)
	cmd.Dir = p.UsageProbeDir
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("claude /usage: %w", err)
	}
	if err := checkUsageResult(out, &p.usageSpent); err != nil {
		return nil, err
	}
	return cacheLimits()
}

// checkUsageResult accepts a result line of a local command. A model turn sets spent and is
// errUsageSpent; an error result or an unknown line is an error for this run only.
func checkUsageResult(out []byte, spent *atomic.Bool) error {
	var r usageResult
	if err := json.Unmarshal(out, &r); err != nil {
		return fmt.Errorf("claude /usage: unknown result: %w", err)
	}
	if r.NumTurns > 0 || r.CostUSD > 0 || r.Usage.Input > 0 || r.Usage.Output > 0 {
		spent.Store(true)
		return errUsageSpent
	}
	if r.IsError {
		return errors.New("claude /usage: Claude Code reported an error")
	}
	return nil
}
