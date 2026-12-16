// Package usage records provider-reported token usage and cost. It never estimates
// numbers a provider did not report.
package usage

import (
	"context"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

type Tracker struct {
	repo Repository
	now  domain.Clock
}

func NewTracker(repo Repository, now domain.Clock) *Tracker { return &Tracker{repo: repo, now: now} }

// Record stores the latest cumulative usage for one task session (replacing older numbers).
func (t *Tracker) Record(ctx context.Context, taskID, provider, sessionID string, u *agent.Usage) error {
	if u == nil {
		return nil
	}
	now := t.now()
	rec := domain.AgentUsage{
		TaskID: taskID, Provider: provider, SessionID: sessionID,
		InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		CacheReadTokens: u.CacheReadTokens, CacheCreationTokens: u.CacheCreationTokens,
		CostUSD: u.CostUSD, Source: u.Source, CreatedAt: now, UpdatedAt: now,
	}
	return t.repo.Upsert(ctx, rec)
}

// ProviderTotal sums usage for one provider.
type ProviderTotal struct {
	Provider            string   `json:"provider"`
	Tasks               int64    `json:"tasks"`
	InputTokens         int64    `json:"input_tokens"`
	OutputTokens        int64    `json:"output_tokens"`
	CacheReadTokens     int64    `json:"cache_read_tokens"`
	CacheCreationTokens int64    `json:"cache_creation_tokens"`
	ReportedCostUSD     *float64 `json:"reported_cost_usd"`
	// CostComplete is false when some sessions reported tokens but no cost, so the
	// cost figure covers only part of the usage.
	CostComplete bool `json:"cost_complete"`
}

// Summary returns per-provider totals since a point in time (zero = all time).
func (t *Tracker) Summary(ctx context.Context, since time.Time) ([]ProviderTotal, error) {
	rows, err := t.repo.UpdatedSince(ctx, since)
	if err != nil {
		return nil, err
	}
	by := map[string]*ProviderTotal{}
	var order []string
	tasks := map[string]map[string]bool{}
	for _, r := range rows {
		pt := by[r.Provider]
		if pt == nil {
			pt = &ProviderTotal{Provider: r.Provider, CostComplete: true}
			by[r.Provider] = pt
			order = append(order, r.Provider)
			tasks[r.Provider] = map[string]bool{}
		}
		tasks[r.Provider][r.TaskID] = true
		pt.InputTokens += r.InputTokens
		pt.OutputTokens += r.OutputTokens
		pt.CacheReadTokens += r.CacheReadTokens
		pt.CacheCreationTokens += r.CacheCreationTokens
		if r.CostUSD != nil {
			c := *r.CostUSD
			if pt.ReportedCostUSD != nil {
				c += *pt.ReportedCostUSD
			}
			pt.ReportedCostUSD = &c
		} else {
			pt.CostComplete = false
		}
	}
	out := make([]ProviderTotal, 0, len(order))
	for _, p := range order {
		by[p].Tasks = int64(len(tasks[p]))
		out = append(out, *by[p])
	}
	return out, nil
}

// ForTask returns usage rows of one task.
func (t *Tracker) ForTask(ctx context.Context, taskID string) ([]domain.AgentUsage, error) {
	return t.repo.ForTask(ctx, taskID)
}
