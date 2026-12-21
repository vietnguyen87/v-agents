package usage

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
)

// sessionFile is one session file's tokens by local day, with the stamp it was read at.
type sessionFile struct {
	mod  time.Time
	size int64
	days []agent.DayUsage
}

// ScanSessions reads the token use of every session the agents keep on disk (each provider
// that is an agent.SessionUsageScanner), re-reading only files whose time or size changed and
// forgetting files that are gone; days are local to loc. The agent cards then sum these for
// the scanned providers instead of hostd's task rows. One provider's error does not stop the
// others; a file that cannot be read keeps its last reading.
func (t *Tracker) ScanSessions(ctx context.Context, providers []agent.Provider, loc *time.Location) error {
	var errs []error
	for _, p := range providers {
		s, ok := p.(agent.SessionUsageScanner)
		if !ok {
			continue
		}
		if err := t.scanProvider(ctx, p.ID(), s, loc); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.ID(), err))
		}
	}
	return errors.Join(errs...)
}

func (t *Tracker) scanProvider(ctx context.Context, id string, s agent.SessionUsageScanner, loc *time.Location) error {
	files, err := s.SessionFiles()
	if err != nil {
		return err
	}
	t.mu.Lock()
	old := t.sessions[id]
	t.mu.Unlock()
	next := make(map[string]sessionFile, len(files))
	var failed int
	for _, f := range files {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if o, ok := old[f.Path]; ok && o.mod.Equal(f.ModTime) && o.size == f.Size {
			next[f.Path] = o
			continue
		}
		days, err := s.SessionDays(f.Path, loc)
		if err != nil {
			failed++
			if o, ok := old[f.Path]; ok {
				next[f.Path] = o
			}
			continue
		}
		next[f.Path] = sessionFile{mod: f.ModTime, size: f.Size, days: days}
	}
	t.mu.Lock()
	t.sessions[id] = next
	t.mu.Unlock()
	if failed > 0 {
		return fmt.Errorf("%d of %d session files could not be read", failed, len(files))
	}
	return nil
}

// sessionTotals sums a scanned provider's days from sinceDay ("" = all); ok is false when the
// provider was never scanned.
func (t *Tracker) sessionTotals(provider, sinceDay string) (tot CardTotals, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	files, ok := t.sessions[provider]
	if !ok {
		return CardTotals{}, false
	}
	for _, f := range files {
		for _, d := range f.days {
			if d.Day < sinceDay {
				continue
			}
			tot.InputTokens += d.InputTokens
			tot.OutputTokens += d.OutputTokens
			tot.CacheReadTokens += d.CacheReadTokens
			tot.CacheCreationTokens += d.CacheCreationTokens
		}
	}
	return tot, true
}
