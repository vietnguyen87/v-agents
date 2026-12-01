// Package usage records provider-reported token usage and cost. It never estimates
// numbers a provider did not report.
package usage

import (
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"personal-ai-workspace/internal/agent"
	"personal-ai-workspace/internal/storage"
)

type Tracker struct{ db *gorm.DB }

func NewTracker(db *gorm.DB) *Tracker { return &Tracker{db: db} }

// Record stores the latest cumulative usage for one task session (replacing older numbers).
func (t *Tracker) Record(taskID, provider, sessionID string, u *agent.Usage) error {
	if u == nil {
		return nil
	}
	now := time.Now().UTC()
	rec := storage.AgentUsage{
		TaskID: taskID, Provider: provider, SessionID: sessionID,
		InputTokens: u.InputTokens, OutputTokens: u.OutputTokens,
		CacheReadTokens: u.CacheReadTokens, CacheCreationTokens: u.CacheCreationTokens,
		CostUSD: u.CostUSD, Source: u.Source, CreatedAt: now, UpdatedAt: now,
	}
	return t.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "task_id"}, {Name: "session_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"input_tokens", "output_tokens", "cache_read_tokens", "cache_creation_tokens", "cost_usd", "source", "updated_at"}),
	}).Create(&rec).Error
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
func (t *Tracker) Summary(since time.Time) ([]ProviderTotal, error) {
	var rows []storage.AgentUsage
	tx := t.db.Model(&storage.AgentUsage{})
	if !since.IsZero() {
		tx = tx.Where("updated_at >= ?", since)
	}
	if err := tx.Find(&rows).Error; err != nil {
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
func (t *Tracker) ForTask(taskID string) ([]storage.AgentUsage, error) {
	var out []storage.AgentUsage
	return out, t.db.Where("task_id = ?", taskID).Find(&out).Error
}
