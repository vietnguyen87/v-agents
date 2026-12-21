// Package usage records provider-reported token usage, cost and plan limits. It never
// estimates numbers a provider did not report.
package usage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

type Tracker struct {
	repo   Repository
	limits LimitStore // nil: plan limits are not kept
	now    domain.Clock

	mu        sync.Mutex
	lastLimit map[string]limitWrite // provider -> last reading RecordLimits wrote

	onLimits func(ctx context.Context, provider string) // nil: nobody is told
	sessions map[string]map[string]sessionFile          // provider -> session file -> its days (ScanSessions)
}

// limitWrite is a reading RecordLimits wrote: its numbers and when.
type limitWrite struct {
	key string
	at  time.Time
}

// limitRewrite is how long RecordLimits skips a reading equal to the last one it wrote.
const limitRewrite = time.Minute

func NewTracker(repo Repository, limits LimitStore, now domain.Clock) *Tracker {
	return &Tracker{repo: repo, limits: limits, now: now, lastLimit: map[string]limitWrite{}, sessions: map[string]map[string]sessionFile{}}
}

// OnLimitsChanged sets f to run after RecordLimits stored a provider's limits with a new
// percentage or reset time (not after a newer observation of the same numbers), so a reading
// that keeps arriving every minute does not announce itself every minute. Set it before use.
func (t *Tracker) OnLimitsChanged(f func(ctx context.Context, provider string)) { t.onLimits = f }

// Record stores the latest cumulative usage for one task session, replacing older numbers,
// and keeps the plan limits reported with it.
func (t *Tracker) Record(ctx context.Context, taskID, provider, sessionID string, u *agent.Usage) error {
	if u == nil {
		return nil
	}
	now := t.now()
	if err := t.repo.ReplaceSession(ctx, taskID, sessionID, sessionRows(taskID, provider, sessionID, u, now, now)); err != nil {
		return err
	}
	_, err := t.saveLimits(ctx, provider, u.Limits) // the caller announces the usage itself
	return err
}

// RecordLimits keeps plan limits an agent reported on their own, without usage (Claude's
// status line, which refreshes every few seconds): a reading with the same numbers as the
// last one written for the provider less than a minute ago is not written again.
func (t *Tracker) RecordLimits(ctx context.Context, provider string, limits []agent.Limit) error {
	if len(limits) == 0 || t.limits == nil {
		return nil
	}
	key := ""
	for _, l := range limits {
		key += fmt.Sprintf("%s %g %d %d;", l.Window, l.UsedPercent, l.WindowMinutes, l.ResetsAt.Unix())
	}
	now := t.now()
	t.mu.Lock()
	last, ok := t.lastLimit[provider]
	if ok && last.key == key && now.Sub(last.at) < limitRewrite {
		t.mu.Unlock()
		return nil
	}
	t.lastLimit[provider] = limitWrite{key: key, at: now}
	t.mu.Unlock()
	moved, err := t.saveLimits(ctx, provider, limits)
	if err != nil {
		t.mu.Lock()
		delete(t.lastLimit, provider) // not written: try again on the next reading
		t.mu.Unlock()
		return err
	}
	if moved && t.onLimits != nil {
		t.onLimits(ctx, provider)
	}
	return nil
}

// RecordLocalLimits keeps the plan limits each provider that is an agent.LimitReader has on
// disk outside hostd's tasks, through RecordLimits. One provider's error does not stop the
// others; the errors are returned joined.
func (t *Tracker) RecordLocalLimits(ctx context.Context, providers []agent.Provider) error {
	return t.recordEach(ctx, providers, func(p agent.Provider) ([]agent.Limit, bool, error) {
		r, ok := p.(agent.LimitReader)
		if !ok {
			return nil, false, nil
		}
		ls, err := r.LocalLimits()
		return ls, true, err
	})
}

// RecordFetchedLimits asks each provider that is an agent.LimitFetcher for the account's
// current plan limits and keeps them through RecordLimits, like RecordLocalLimits.
func (t *Tracker) RecordFetchedLimits(ctx context.Context, providers []agent.Provider) error {
	return t.recordEach(ctx, providers, func(p agent.Provider) ([]agent.Limit, bool, error) {
		f, ok := p.(agent.LimitFetcher)
		if !ok {
			return nil, false, nil
		}
		ls, err := f.FetchLimits(ctx)
		return ls, true, err
	})
}

// recordEach keeps the limits read reports for each provider it applies to (ok).
func (t *Tracker) recordEach(ctx context.Context, providers []agent.Provider, read func(agent.Provider) ([]agent.Limit, bool, error)) error {
	var errs []error
	for _, p := range providers {
		ls, ok, err := read(p)
		if !ok {
			continue
		}
		if err == nil {
			err = t.RecordLimits(ctx, p.ID(), ls)
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.ID(), err))
		}
	}
	return errors.Join(errs...)
}

func (t *Tracker) saveLimits(ctx context.Context, provider string, ls []agent.Limit) (bool, error) {
	if len(ls) == 0 || t.limits == nil {
		return false, nil
	}
	limits := make([]domain.PlanLimit, len(ls))
	for i, l := range ls {
		limits[i] = domain.PlanLimit(l)
	}
	return t.limits.Save(ctx, provider, limits)
}

// sessionRows turns one session's usage into its rows: one per model when the source split
// it, else one without a model. A reported cost covers the whole session and cannot be split
// by model, so a session with a cost keeps one row.
func sessionRows(taskID, provider, sessionID string, u *agent.Usage, created, updated time.Time) []domain.AgentUsage {
	base := domain.AgentUsage{TaskID: taskID, Provider: provider, SessionID: sessionID, Source: u.Source,
		SourceFile: u.SourceFile, CreatedAt: created, UpdatedAt: updated}
	if len(u.ByModel) == 0 || u.CostUSD != nil {
		r := base
		r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheCreationTokens =
			u.InputTokens, u.OutputTokens, u.CacheReadTokens, u.CacheCreationTokens
		r.CostUSD = u.CostUSD
		return []domain.AgentUsage{r}
	}
	rows := make([]domain.AgentUsage, len(u.ByModel))
	for i, m := range u.ByModel {
		r := base
		r.Model = m.Model
		r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheCreationTokens =
			m.InputTokens, m.OutputTokens, m.CacheReadTokens, m.CacheCreationTokens
		rows[i] = r
	}
	return rows
}

// BackfillModels splits rows stored before rows carried a model by the models named in the
// session's transcript, found from its provider session id. A row is split only when the
// transcript's totals equal its stored numbers, and it keeps its times, so no figure and no
// period changes; every other row stays without a model and shows as "unknown". It returns
// how many rows were split.
func (t *Tracker) BackfillModels(ctx context.Context, provider func(id string) (agent.Provider, error)) (int, error) {
	pending, err := t.repo.WithoutModel(ctx)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, r := range pending {
		p, err := provider(r.Provider)
		if err != nil {
			continue
		}
		loc, ok := p.(agent.TranscriptLocator)
		if !ok {
			continue
		}
		path, ok := loc.TranscriptFor(r.ProviderSessionID)
		if !ok {
			continue
		}
		u, err := p.Usage(agent.UsageSource{TranscriptPath: path})
		if err != nil || u == nil || !slices.ContainsFunc(u.ByModel, func(m agent.ModelUsage) bool { return m.Model != "" }) ||
			u.CostUSD != nil || u.InputTokens != r.InputTokens ||
			u.OutputTokens != r.OutputTokens || u.CacheReadTokens != r.CacheReadTokens || u.CacheCreationTokens != r.CacheCreationTokens {
			continue
		}
		split := *u
		split.Source = r.Source
		if err := t.repo.ReplaceSession(ctx, r.TaskID, r.SessionID,
			sessionRows(r.TaskID, r.Provider, r.SessionID, &split, r.CreatedAt, r.UpdatedAt)); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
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
	return totals(rows), nil
}

// totals sums rows per provider, in provider name order; a task counts once however many
// sessions and models it has.
func totals(rows []domain.AgentUsage) []ProviderTotal {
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
	slices.Sort(order) // name order: rows are rewritten on every reading, so their order moves
	out := make([]ProviderTotal, 0, len(order))
	for _, p := range order {
		by[p].Tasks = int64(len(tasks[p]))
		out = append(out, *by[p])
	}
	return out
}

// ForTask returns usage rows of one task.
func (t *Tracker) ForTask(ctx context.Context, taskID string) ([]domain.AgentUsage, error) {
	return t.repo.ForTask(ctx, taskID)
}
