package hookclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
)

// LimitsFileName is the file `hostd statusline --limits-file` writes in Claude Code sessions
// that hostd did not start (a terminal, an IDE), under the daemon's data directory. The
// daemon reads it with Claude Code's own usage cache, so the plan limits follow every
// Claude session on the machine, not only hostd's tasks.
const LimitsFileName = "claude-statusline-limits.json"

// maxLimitsFile bounds the read of the limits file: it holds two windows of numbers.
const maxLimitsFile = 4 << 10

// limitsFile is the file's content: the status line payload (LimitsPayload) and when the
// status line saw it.
type limitsFile struct {
	ObservedAtMs int64           `json:"observed_at_ms"`
	Limits       json.RawMessage `json:"limits"`
}

// statusLineWindows are the plan-limit windows of Claude's status line (Claude Code 2.1.334)
// and their lengths in minutes.
var statusLineWindows = []struct {
	name    string
	minutes int
}{{"five_hour", 300}, {"seven_day", 10080}}

// ParseLimits reads a status line payload, {"five_hour": {"used_percentage", "resets_at"},
// "seven_day": {…}} (numbers, Unix seconds), as limits observed at observed. A window
// missing or without both numbers is no reading; a payload that is not JSON is an error.
// task.HookHandler reads the payload posted from hostd's tasks the same way on its own, as a
// core package may not import this adapter.
func ParseLimits(payload []byte, observed time.Time) ([]agent.Limit, error) {
	var in map[string]*struct {
		Used   *float64 `json:"used_percentage"`
		Resets int64    `json:"resets_at"`
	}
	if err := json.Unmarshal(payload, &in); err != nil {
		return nil, fmt.Errorf("status line payload is not JSON: %w", err)
	}
	var limits []agent.Limit
	for _, w := range statusLineWindows {
		x := in[w.name]
		if x == nil || x.Used == nil || x.Resets <= 0 {
			continue
		}
		limits = append(limits, agent.Limit{Window: w.name, UsedPercent: *x.Used, WindowMinutes: w.minutes,
			ResetsAt: time.Unix(x.Resets, 0).UTC(), ObservedAt: observed.UTC()})
	}
	return limits, nil
}

// WriteLimitsFile replaces the file at path with payload observed at now, mode 0600. The
// write goes through a temporary file and a rename, so the daemon never reads half a file
// while several Claude sessions write it.
func WriteLimitsFile(path string, payload []byte, now time.Time) error {
	b, err := json.Marshal(limitsFile{ObservedAtMs: now.UnixMilli(), Limits: payload})
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".limits-*.tmp")
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	cerr := f.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(f.Name())
		return err
	}
	if err := os.Rename(f.Name(), path); err != nil {
		os.Remove(f.Name())
		return err
	}
	return nil
}

// ReadLimitsFile reads the limits WriteLimitsFile wrote, observed when the status line saw
// them. No file, a file that is not a small regular file, or content it does not know is no
// reading (nil, nil); only a file that exists but cannot be read is an error.
func ReadLimitsFile(path string) ([]agent.Limit, error) {
	if path == "" {
		return nil, nil
	}
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, nil
	case err != nil:
		return nil, err
	case !fi.Mode().IsRegular() || fi.Size() > maxLimitsFile:
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var f limitsFile
	if json.Unmarshal(raw, &f) != nil || f.ObservedAtMs <= 0 || len(f.Limits) == 0 {
		return nil, nil
	}
	limits, err := ParseLimits(f.Limits, time.UnixMilli(f.ObservedAtMs))
	if err != nil {
		return nil, nil
	}
	return limits, nil
}
