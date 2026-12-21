package usage

import (
	"context"
	"math"
	"time"
)

// Period is the span an agent card sums.
type Period string

const (
	PeriodToday Period = "today" // since midnight in the host's zone
	Period7Days Period = "7d"    // the last 7 × 24 hours
	PeriodAll   Period = "all"
)

// ParsePeriod accepts "today" (also the default for ""), "7d" and "all".
func ParsePeriod(s string) (Period, bool) {
	switch p := Period(s); p {
	case "":
		return PeriodToday, true
	case PeriodToday, Period7Days, PeriodAll:
		return p, true
	}
	return "", false
}

// start returns the local midnight p starts at for now (zero for all time): today, or six
// days before today for 7d (today and the six days before), in now's zone.
func (p Period) start(now time.Time) time.Time {
	y, m, d := now.Date()
	switch p {
	case PeriodToday:
		return time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	case Period7Days:
		return time.Date(y, m, d-6, 0, 0, 0, 0, now.Location())
	}
	return time.Time{}
}

// AgentInfo is an installed agent as the provider registry reports it.
type AgentInfo struct {
	Provider string
	Version  string
}

// Cards is what the Resources tab draws: one card per installed agent.
type Cards struct {
	Period Period      `json:"period"`
	Since  *time.Time  `json:"since,omitempty"`
	Agents []AgentCard `json:"agents"`
}

// AgentCard sums one agent's usage over the period. Limits are the newest reading whatever
// the period; an agent that reported none has an empty list.
type AgentCard struct {
	Provider     string      `json:"provider"`
	Version      string      `json:"version"`
	RunningTasks int         `json:"running_tasks"`
	Limits       []CardLimit `json:"limits"`
	Totals       CardTotals  `json:"totals"`
}

// CardLimit is one plan-limit window. Stale: its reset time has passed since the reading,
// so the percentage no longer holds.
type CardLimit struct {
	Window        string    `json:"window"`
	WindowMinutes int       `json:"window_minutes"`
	UsedPercent   float64   `json:"used_percent"`
	ResetsAt      time.Time `json:"resets_at"`
	ObservedAt    time.Time `json:"observed_at"`
	Stale         bool      `json:"stale"`
}

// CardTotals are an agent's tokens over the period. CacheHitPercent is the cached share of
// all input (cache reads over uncached input, cache reads and cache writes), to one decimal;
// nil when there was no input.
type CardTotals struct {
	InputTokens         int64    `json:"input_tokens"`
	OutputTokens        int64    `json:"output_tokens"`
	CacheReadTokens     int64    `json:"cache_read_tokens"`
	CacheCreationTokens int64    `json:"cache_creation_tokens"`
	CacheHitPercent     *float64 `json:"cache_hit_percent"`
}

// Cards builds one card per agent, in the order given. An agent whose sessions ScanSessions
// read sums every session on the machine by the day its tokens were spent; any other agent
// sums hostd's task rows updated in the period (a session counts fully in the period of its
// last update, as rows are cumulative per session).
func (t *Tracker) Cards(ctx context.Context, period Period, now time.Time, agents []AgentInfo) (Cards, error) {
	out := Cards{Period: period, Agents: []AgentCard{}}
	since := period.start(now)
	sinceDay := ""
	if !since.IsZero() {
		utc := since.UTC()
		out.Since = &utc
		sinceDay = since.Format(time.DateOnly)
	}
	rows, err := t.repo.UpdatedSince(ctx, since)
	if err != nil {
		return Cards{}, err
	}
	active, err := t.repo.ActiveTasks(ctx)
	if err != nil {
		return Cards{}, err
	}
	var limits map[string][]CardLimit
	if t.limits != nil {
		stored, err := t.limits.Latest(ctx)
		if err != nil {
			return Cards{}, err
		}
		limits = map[string][]CardLimit{}
		for p, ls := range stored {
			for _, l := range ls {
				limits[p] = append(limits[p], CardLimit{Window: l.Window, WindowMinutes: l.WindowMinutes, UsedPercent: l.UsedPercent,
					ResetsAt: l.ResetsAt, ObservedAt: l.ObservedAt, Stale: l.ResetsAt.Before(now)})
			}
		}
	}
	sums := map[string]ProviderTotal{}
	for _, pt := range totals(rows) {
		sums[pt.Provider] = pt
	}
	for _, a := range agents {
		card := AgentCard{Provider: a.Provider, Version: a.Version, RunningTasks: active[a.Provider], Limits: limits[a.Provider]}
		if card.Limits == nil {
			card.Limits = []CardLimit{}
		}
		tot, scanned := t.sessionTotals(a.Provider, sinceDay)
		if !scanned {
			pt := sums[a.Provider]
			tot = CardTotals{InputTokens: pt.InputTokens, OutputTokens: pt.OutputTokens,
				CacheReadTokens: pt.CacheReadTokens, CacheCreationTokens: pt.CacheCreationTokens}
		}
		if in := tot.InputTokens + tot.CacheReadTokens + tot.CacheCreationTokens; in > 0 {
			hit := math.Round(float64(tot.CacheReadTokens)*1000/float64(in)) / 10
			tot.CacheHitPercent = &hit
		}
		card.Totals = tot
		out.Agents = append(out.Agents, card)
	}
	return out, nil
}
