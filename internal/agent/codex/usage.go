package codex

import (
	"bytes"
	"encoding/json"
	"io/fs"
	"path/filepath"
	"strings"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
)

// Rollout usage lines (Codex's internal format, verified with codex-cli 0.177.3):
//
//	{"timestamp":…,"type":"turn_context","payload":{"model":"gpt-6.3-astra",…}}
//	{"timestamp":…,"type":"event_msg","payload":{"type":"token_count",
//	  "info":{"total_token_usage":{"input_tokens","cached_input_tokens","cache_write_input_tokens",
//	  "output_tokens","reasoning_output_tokens","total_tokens"},…},
//	  "rate_limits":{"primary":{"used_percent","window_minutes","resets_at"},"secondary":{…},…}}}
//
// total_token_usage is cumulative for the session. input_tokens includes the cached input,
// and reasoning_output_tokens is already inside output_tokens (total = input + output).
type tokenCountLine struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Payload   struct {
		Type string `json:"type"`
		Info *struct {
			Total *struct {
				Input      int64 `json:"input_tokens"`
				Cached     int64 `json:"cached_input_tokens"`
				CacheWrite int64 `json:"cache_write_input_tokens"`
				Output     int64 `json:"output_tokens"`
			} `json:"total_token_usage"`
		} `json:"info"`
		RateLimits *struct {
			Primary   *rateWindow `json:"primary"`
			Secondary *rateWindow `json:"secondary"`
		} `json:"rate_limits"`
	} `json:"payload"`
}

type rateWindow struct {
	UsedPercent   *float64 `json:"used_percent"`
	WindowMinutes int      `json:"window_minutes"`
	ResetsAt      int64    `json:"resets_at"` // Unix seconds
}

type turnContextLine struct {
	Type    string `json:"type"`
	Payload struct {
		Model string `json:"model"`
	} `json:"payload"`
}

// rolloutUsage reads a session's usage from the last token_count event in the last
// maxRolloutRead bytes of its rollout, the model from the last turn_context, and the plan
// limits from the last token_count whose rate_limits is not null. It stores numbers only.
// No token_count with usage → nil.
func rolloutUsage(path string) (*agent.Usage, error) {
	var (
		last   *tokenCountLine
		limits []agent.Limit
		model  string
	)
	_, err := scanRollout(path, -1, func(line []byte) {
		switch {
		case bytes.Contains(line, []byte(`"token_count"`)):
			var l tokenCountLine
			if json.Unmarshal(line, &l) != nil || l.Type != "event_msg" || l.Payload.Type != "token_count" {
				return
			}
			if l.Payload.Info != nil && l.Payload.Info.Total != nil {
				last = &l
			}
			if ls := l.limits(); ls != nil {
				limits = ls
			}
		case bytes.Contains(line, []byte(`"turn_context"`)):
			var l turnContextLine
			if json.Unmarshal(line, &l) == nil && l.Type == "turn_context" && l.Payload.Model != "" {
				model = l.Payload.Model
			}
		}
	})
	if err != nil || last == nil {
		return nil, err
	}
	t := last.Payload.Info.Total
	u := &agent.Usage{
		InputTokens:         max(0, t.Input-t.Cached),
		OutputTokens:        t.Output,
		CacheReadTokens:     t.Cached,
		CacheCreationTokens: t.CacheWrite,
		Source:              "codex rollout",
		SourceFile:          filepath.Base(path),
		Limits:              limits,
	}
	if model != "" {
		u.ByModel = []agent.ModelUsage{{Model: model, InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
			CacheReadTokens: u.CacheReadTokens, CacheCreationTokens: u.CacheCreationTokens}}
	}
	return u, nil
}

// limits returns the line's windows that carry a percentage and a reset time, observed at
// the line's timestamp; nil when there is none or the line has no readable timestamp.
func (l *tokenCountLine) limits() []agent.Limit {
	rl := l.Payload.RateLimits
	at, err := time.Parse(time.RFC3339Nano, l.Timestamp)
	if rl == nil || err != nil {
		return nil
	}
	var out []agent.Limit
	for _, w := range []struct {
		name string
		w    *rateWindow
	}{{"primary", rl.Primary}, {"secondary", rl.Secondary}} {
		if w.w == nil || w.w.UsedPercent == nil || w.w.ResetsAt <= 0 {
			continue
		}
		out = append(out, agent.Limit{Window: w.name, UsedPercent: *w.w.UsedPercent, WindowMinutes: w.w.WindowMinutes,
			ResetsAt: time.Unix(w.w.ResetsAt, 0).UTC(), ObservedAt: at.UTC()})
	}
	return out
}

// LocalLimits reads the plan limits from the most recently written rollout under
// $CODEX_HOME/sessions. Codex writes them on every turn, in hostd's tasks or not, so this is
// the account's latest reading. No sessions directory, no rollout, or a newest rollout
// without limits → nil.
func (p *Provider) LocalLimits() ([]agent.Limit, error) {
	root, err := sessionsRoot()
	if err != nil {
		return nil, nil
	}
	var newest string
	var newestAt time.Time
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() || !strings.HasPrefix(d.Name(), "rollout-") || filepath.Ext(d.Name()) != ".jsonl" {
			return nil // an unreadable directory is skipped, not fatal
		}
		if fi, err := d.Info(); err == nil && fi.ModTime().After(newestAt) {
			newest, newestAt = path, fi.ModTime()
		}
		return nil
	})
	if newest == "" {
		return nil, nil
	}
	u, err := rolloutUsage(newest)
	if err != nil || u == nil {
		return nil, err
	}
	return u.Limits, nil
}
