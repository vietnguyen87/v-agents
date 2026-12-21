package codex

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
)

// SessionFiles lists every rollout under $CODEX_HOME/sessions: each session Codex ran on this
// machine (terminal, IDE, hostd's tasks).
func (p *Provider) SessionFiles() ([]agent.SessionFile, error) {
	root, err := sessionsRoot()
	if err != nil {
		return nil, nil
	}
	return agent.WalkSessionFiles(root, func(name string) bool {
		return strings.HasPrefix(name, "rollout-") && filepath.Ext(name) == ".jsonl"
	})
}

// SessionDays splits a rollout's tokens by the local day they were spent. Its token_count
// events are cumulative for the session, so each event adds what grew since the one before
// to the day of its timestamp.
func (p *Provider) SessionDays(path string, loc *time.Location) ([]agent.DayUsage, error) {
	f, err := openRollout(path) // the path guard
	if err != nil {
		return nil, err
	}
	f.Close()
	days := map[string]*agent.DayUsage{}
	var prevIn, prevCached, prevWrite, prevOut int64
	err = agent.EachLine(path, maxRolloutLine, func(line []byte) {
		if !bytes.Contains(line, []byte(`"token_count"`)) {
			return
		}
		var l tokenCountLine
		if json.Unmarshal(line, &l) != nil || l.Type != "event_msg" || l.Payload.Type != "token_count" ||
			l.Payload.Info == nil || l.Payload.Info.Total == nil {
			return
		}
		at, err := time.Parse(time.RFC3339Nano, l.Timestamp)
		if err != nil {
			return
		}
		t := l.Payload.Info.Total
		in, cached, write, out := t.Input-prevIn, t.Cached-prevCached, t.CacheWrite-prevWrite, t.Output-prevOut
		prevIn, prevCached, prevWrite, prevOut = t.Input, t.Cached, t.CacheWrite, t.Output
		if in < 0 || cached < 0 || write < 0 || out < 0 {
			return // the counts restarted: nothing new to add
		}
		day := at.In(loc).Format(time.DateOnly)
		d := days[day]
		if d == nil {
			d = &agent.DayUsage{Day: day}
			days[day] = d
		}
		d.InputTokens += max(0, in-cached) // input_tokens includes the cached input
		d.OutputTokens += out
		d.CacheReadTokens += cached
		d.CacheCreationTokens += write
	})
	if err != nil {
		return nil, err
	}
	out := make([]agent.DayUsage, 0, len(days))
	for _, d := range days {
		if *d != (agent.DayUsage{Day: d.Day}) {
			out = append(out, *d)
		}
	}
	slices.SortFunc(out, func(a, b agent.DayUsage) int { return strings.Compare(a.Day, b.Day) })
	return out, nil
}
