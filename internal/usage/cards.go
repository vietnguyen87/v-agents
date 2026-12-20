package usage

import (
	"cmp"
	"context"
	"math"
	"slices"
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

// start returns when p starts for now (zero for all time); "today" uses now's zone.
func (p Period) start(now time.Time) time.Time {
	switch p {
	case PeriodToday:
		y, m, d := now.Date()
		return time.Date(y, m, d, 0, 0, 0, 0, now.Location())
	case Period7Days:
		return now.Add(-7 * 24 * time.Hour)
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
	Provider     string       `json:"provider"`
	Version      string       `json:"version"`
	RunningTasks int          `json:"running_tasks"`
	Limits       []CardLimit  `json:"limits"`
	Totals       CardTotals   `json:"totals"`
	ByModel      []ModelShare `json:"by_model"`
	TopTasks     []TopTask    `json:"top_tasks"`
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

// CardTotals are an agent's totals over the period. CacheHitPercent is the cached share of
// all input (cache reads over uncached input, cache reads and cache writes), to one
// decimal; nil when there was no input.
type CardTotals struct {
	Tasks               int64    `json:"tasks"`
	InputTokens         int64    `json:"input_tokens"`
	OutputTokens        int64    `json:"output_tokens"`
	CacheReadTokens     int64    `json:"cache_read_tokens"`
	CacheCreationTokens int64    `json:"cache_creation_tokens"`
	CacheHitPercent     *float64 `json:"cache_hit_percent"`
	ReportedCostUSD     *float64 `json:"reported_cost_usd"`
	CostComplete        bool     `json:"cost_complete"`
}

// ModelShare is one model's output over the period and how many tasks used it.
type ModelShare struct {
	Model        string `json:"model"`
	OutputTokens int64  `json:"output_tokens"`
	Tasks        int64  `json:"tasks"`
}

// TopTask is one of an agent's largest tasks by output over the period.
type TopTask struct {
	TaskID       string `json:"task_id"`
	Title        string `json:"title"`
	OutputTokens int64  `json:"output_tokens"`
}

const topTasks = 3

// Cards builds one card per agent, in the order given, from the rows updated in the period.
// A session counts fully in the period of its last update (rows are cumulative per session).
func (t *Tracker) Cards(ctx context.Context, period Period, now time.Time, agents []AgentInfo) (Cards, error) {
	out := Cards{Period: period, Agents: []AgentCard{}}
	since := period.start(now)
	if !since.IsZero() {
		utc := since.UTC()
		out.Since = &utc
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
	type key struct{ provider, name string }
	models, tasks := map[key]*ModelShare{}, map[key]*TopTask{}
	modelTasks := map[key]map[string]bool{}
	for _, r := range rows {
		name := r.Model
		if name == "" {
			name = "unknown"
		}
		mk := key{r.Provider, name}
		if models[mk] == nil {
			models[mk], modelTasks[mk] = &ModelShare{Model: name}, map[string]bool{}
		}
		models[mk].OutputTokens += r.OutputTokens
		modelTasks[mk][r.TaskID] = true
		tk := key{r.Provider, r.TaskID}
		if tasks[tk] == nil {
			tasks[tk] = &TopTask{TaskID: r.TaskID}
		}
		tasks[tk].OutputTokens += r.OutputTokens
	}

	var topIDs []string
	for _, a := range agents {
		card := AgentCard{Provider: a.Provider, Version: a.Version, RunningTasks: active[a.Provider],
			Limits: limits[a.Provider], ByModel: []ModelShare{}, TopTasks: []TopTask{}}
		if card.Limits == nil {
			card.Limits = []CardLimit{}
		}
		pt := sums[a.Provider]
		card.Totals = CardTotals{Tasks: pt.Tasks, InputTokens: pt.InputTokens, OutputTokens: pt.OutputTokens,
			CacheReadTokens: pt.CacheReadTokens, CacheCreationTokens: pt.CacheCreationTokens,
			ReportedCostUSD: pt.ReportedCostUSD, CostComplete: pt.CostComplete}
		if in := pt.InputTokens + pt.CacheReadTokens + pt.CacheCreationTokens; in > 0 {
			hit := math.Round(float64(pt.CacheReadTokens)*1000/float64(in)) / 10
			card.Totals.CacheHitPercent = &hit
		}
		for k, m := range models {
			if k.provider == a.Provider {
				m.Tasks = int64(len(modelTasks[k]))
				card.ByModel = append(card.ByModel, *m)
			}
		}
		slices.SortFunc(card.ByModel, func(x, y ModelShare) int {
			return cmp.Or(cmp.Compare(y.OutputTokens, x.OutputTokens), cmp.Compare(x.Model, y.Model))
		})
		for k, tt := range tasks {
			if k.provider == a.Provider {
				card.TopTasks = append(card.TopTasks, *tt)
			}
		}
		slices.SortFunc(card.TopTasks, func(x, y TopTask) int {
			return cmp.Or(cmp.Compare(y.OutputTokens, x.OutputTokens), cmp.Compare(x.TaskID, y.TaskID))
		})
		card.TopTasks = card.TopTasks[:min(topTasks, len(card.TopTasks))]
		for _, tt := range card.TopTasks {
			topIDs = append(topIDs, tt.TaskID)
		}
		out.Agents = append(out.Agents, card)
	}
	if len(topIDs) == 0 {
		return out, nil
	}
	titles, err := t.repo.TaskTitles(ctx, topIDs)
	if err != nil {
		return Cards{}, err
	}
	for i := range out.Agents {
		for j := range out.Agents[i].TopTasks {
			out.Agents[i].TopTasks[j].Title = titles[out.Agents[i].TopTasks[j].TaskID]
		}
	}
	return out, nil
}
