package codex

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
)

// Codex's app server (the JSON-RPC protocol its IDE extension uses, one JSON object per line
// on stdin/stdout) answers `account/rateLimits/read` with the account's limits as OpenAI
// reports them (verified with codex-cli 0.177.3):
//
//	{"rateLimits":{"limitId":"codex","primary":{"usedPercent":0,"windowDurationMins":300,"resetsAt":1797872346},
//	 "secondary":{"usedPercent":2,"windowDurationMins":10080,"resetsAt":1798333112},…},…}
//
// Codex keeps its own sign-in (and refreshes it); hostd sends no credentials.
type rateLimitsResult struct {
	RateLimits *struct {
		Primary   *appWindow `json:"primary"`
		Secondary *appWindow `json:"secondary"`
	} `json:"rateLimits"`
}

type appWindow struct {
	UsedPercent        *float64 `json:"usedPercent"`
	WindowDurationMins int      `json:"windowDurationMins"`
	ResetsAt           int64    `json:"resetsAt"` // Unix seconds
}

// rpcReply is one line from the app server: a reply carries the request's id.
type rpcReply struct {
	ID     *int            `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// fetchTimeout bounds one app-server run; maxReplyLine bounds one line read from it.
const (
	fetchTimeout = 30 * time.Second
	maxReplyLine = 4 << 20
)

// FetchLimits starts `codex app-server`, asks for the account's rate limits and stops it.
// The windows keep the rollout's names (primary, secondary), observed now.
func (p *Provider) FetchLimits(ctx context.Context) ([]agent.Limit, error) {
	bin, err := exec.LookPath(p.Path)
	if err != nil {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "app-server")
	cmd.WaitDelay = time.Second
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("codex app-server: %w", err)
	}
	defer func() {
		in.Close()
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	raw, err := askRateLimits(in, out)
	if err != nil {
		return nil, fmt.Errorf("codex app-server: %w", err)
	}
	return appServerLimits(raw, time.Now()), nil
}

// askRateLimits sends the handshake and the request, and returns the request's result.
func askRateLimits(in io.Writer, out io.Reader) (json.RawMessage, error) {
	for _, msg := range []string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"clientInfo":{"name":"hostd","version":"1"}}}`,
		`{"jsonrpc":"2.0","method":"initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"account/rateLimits/read"}`,
	} {
		if _, err := io.WriteString(in, msg+"\n"); err != nil {
			return nil, err
		}
	}
	sc := bufio.NewScanner(out)
	sc.Buffer(make([]byte, 0, 64<<10), maxReplyLine)
	for sc.Scan() {
		var r rpcReply
		if json.Unmarshal(sc.Bytes(), &r) != nil || r.ID == nil || *r.ID != 2 {
			continue // notifications and the initialize reply
		}
		if r.Error != nil {
			return nil, errors.New(r.Error.Message)
		}
		return r.Result, nil
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("no answer to account/rateLimits/read")
}

// appServerLimits turns the result into limits observed at now; a window without a
// percentage, a length or a reset time is no reading, and an unknown shape gives none.
func appServerLimits(raw json.RawMessage, now time.Time) []agent.Limit {
	var r rateLimitsResult
	if json.Unmarshal(raw, &r) != nil || r.RateLimits == nil {
		return nil
	}
	var out []agent.Limit
	for _, w := range []struct {
		name string
		w    *appWindow
	}{{"primary", r.RateLimits.Primary}, {"secondary", r.RateLimits.Secondary}} {
		if w.w == nil || w.w.UsedPercent == nil || w.w.WindowDurationMins <= 0 || w.w.ResetsAt <= 0 {
			continue
		}
		out = append(out, agent.Limit{Window: w.name, UsedPercent: *w.w.UsedPercent, WindowMinutes: w.w.WindowDurationMins,
			ResetsAt: time.Unix(w.w.ResetsAt, 0).UTC(), ObservedAt: now.UTC()})
	}
	return out
}
