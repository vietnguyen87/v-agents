package claude

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
)

// maxTranscriptLine bounds one transcript line read for usage; longer lines (a pasted file, a
// large tool result) hold no assistant usage worth the memory.
const maxTranscriptLine = 16 << 20

// transcriptLine is the part of a transcript line that carries a message's usage (verified
// with Claude Code 2.1.334). Streamed chunks of one message repeat its id.
type transcriptLine struct {
	Type      string `json:"type"`
	UUID      string `json:"uuid"`
	Timestamp string `json:"timestamp"`
	Message   *struct {
		ID    string `json:"id"`
		Model string `json:"model"`
		Usage *struct {
			Input         int64 `json:"input_tokens"`
			Output        int64 `json:"output_tokens"`
			CacheRead     int64 `json:"cache_read_input_tokens"`
			CacheCreation int64 `json:"cache_creation_input_tokens"`
		} `json:"usage"`
	} `json:"message"`
}

// SessionFiles lists every transcript under ~/.claude/projects: each session Claude Code ran
// on this machine (terminal, IDE, hostd's tasks), subagents included.
func (p *Provider) SessionFiles() ([]agent.SessionFile, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, nil
	}
	return agent.WalkSessionFiles(filepath.Join(home, ".claude", "projects"), func(name string) bool {
		return strings.HasSuffix(name, ".jsonl")
	})
}

// SessionDays sums a transcript's assistant messages by the local day of their timestamp,
// each message once (its last chunk), Claude Code's own notices left out.
func (p *Provider) SessionDays(path string, loc *time.Location) ([]agent.DayUsage, error) {
	if err := validTranscript(path); err != nil {
		return nil, err
	}
	type msg struct {
		day string
		u   agent.DayUsage
	}
	byID := map[string]msg{}
	err := agent.EachLine(path, maxTranscriptLine, func(line []byte) {
		if !bytes.Contains(line, []byte(`"assistant"`)) || !bytes.Contains(line, []byte(`"usage"`)) {
			return
		}
		var l transcriptLine
		if json.Unmarshal(line, &l) != nil || l.Type != "assistant" || l.Message == nil || l.Message.Usage == nil ||
			l.Message.Model == syntheticModel {
			return
		}
		at, err := time.Parse(time.RFC3339Nano, l.Timestamp)
		if err != nil {
			return
		}
		id := l.Message.ID
		if id == "" {
			id = l.UUID
		}
		u := l.Message.Usage
		byID[id] = msg{day: at.In(loc).Format(time.DateOnly), u: agent.DayUsage{
			InputTokens: u.Input, OutputTokens: u.Output, CacheReadTokens: u.CacheRead, CacheCreationTokens: u.CacheCreation}}
	})
	if err != nil {
		return nil, err
	}
	days := map[string]*agent.DayUsage{}
	for _, m := range byID {
		d := days[m.day]
		if d == nil {
			d = &agent.DayUsage{Day: m.day}
			days[m.day] = d
		}
		d.InputTokens += m.u.InputTokens
		d.OutputTokens += m.u.OutputTokens
		d.CacheReadTokens += m.u.CacheReadTokens
		d.CacheCreationTokens += m.u.CacheCreationTokens
	}
	return sortedDays(days), nil
}

// sortedDays lists days oldest first.
func sortedDays(days map[string]*agent.DayUsage) []agent.DayUsage {
	out := make([]agent.DayUsage, 0, len(days))
	for _, d := range days {
		out = append(out, *d)
	}
	slices.SortFunc(out, func(a, b agent.DayUsage) int { return strings.Compare(a.Day, b.Day) })
	return out
}
