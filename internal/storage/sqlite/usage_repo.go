package sqlite

import (
	"context"
	"time"

	"gorm.io/gorm"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/usage"
)

// UsageRepo implements usage.Repository on the agent_usage table.
type UsageRepo struct{ db *gorm.DB }

func NewUsageRepo(db *gorm.DB) *UsageRepo { return &UsageRepo{db: db} }

// ReplaceSession deletes the session's rows, and the task's rows read from the same source
// file (an earlier session the new one resumed), then inserts rows, in one transaction (a
// savepoint inside the transaction carried in ctx). The rows keep the created_at of the
// first replaced row.
func (r *UsageRepo) ReplaceSession(ctx context.Context, taskID, sessionID string, rows []domain.AgentUsage) error {
	file := ""
	if len(rows) > 0 {
		file = rows[0].SourceFile
	}
	return conn(ctx, r.db).Transaction(func(tx *gorm.DB) error {
		replaced := func() *gorm.DB {
			return tx.Where("task_id = ? AND (session_id = ? OR (? <> '' AND source_file = ?))", taskID, sessionID, file, file)
		}
		var first agentUsageRow
		if err := replaced().Order("created_at").Limit(1).Find(&first).Error; err != nil {
			return err
		}
		if err := replaced().Delete(&agentUsageRow{}).Error; err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		out := make([]agentUsageRow, len(rows))
		for i, u := range rows {
			u.ID = 0
			if first.ID != 0 {
				u.CreatedAt = first.CreatedAt
			}
			out[i] = agentUsageRow(u)
		}
		return tx.Create(&out).Error
	})
}

// UpdatedSince compares in UTC, the zone every row is stored in (as text).
func (r *UsageRepo) UpdatedSince(ctx context.Context, since time.Time) ([]domain.AgentUsage, error) {
	q := conn(ctx, r.db).Model(&agentUsageRow{})
	if !since.IsZero() {
		q = q.Where("updated_at >= ?", since.UTC())
	}
	return r.find(q.Order("id"))
}

func (r *UsageRepo) ForTask(ctx context.Context, taskID string) ([]domain.AgentUsage, error) {
	return r.find(conn(ctx, r.db).Where("task_id = ?", taskID).Order("id"))
}

func (r *UsageRepo) WithoutModel(ctx context.Context) ([]usage.PendingModel, error) {
	var rows []struct {
		Usage             agentUsageRow `gorm:"embedded"`
		ProviderSessionID string
	}
	err := conn(ctx, r.db).Table("agent_usage AS u").
		Select("u.*, s.provider_session_id").
		Joins("JOIN agent_sessions s ON s.id = u.session_id").
		Where("u.model = '' AND u.cost_usd IS NULL AND s.provider_session_id <> ''").
		Order("u.id").Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make([]usage.PendingModel, len(rows))
	for i, p := range rows {
		out[i] = usage.PendingModel{AgentUsage: domain.AgentUsage(p.Usage), ProviderSessionID: p.ProviderSessionID}
	}
	return out, nil
}

func (r *UsageRepo) TaskTitles(ctx context.Context, ids []string) (map[string]string, error) {
	var rows []struct{ ID, Title string }
	if err := conn(ctx, r.db).Model(&taskRow{}).Select("id, title").Where("id IN ?", ids).Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, t := range rows {
		out[t.ID] = t.Title
	}
	return out, nil
}

func (r *UsageRepo) ActiveTasks(ctx context.Context) (map[string]int, error) {
	var rows []struct {
		Provider string
		N        int
	}
	active := []domain.TaskStatus{domain.StatusRunning, domain.StatusWaitingForInput, domain.StatusWaitingForApproval}
	if err := conn(ctx, r.db).Model(&taskRow{}).Select("provider, COUNT(*) AS n").Where("status IN ?", active).
		Group("provider").Scan(&rows).Error; err != nil {
		return nil, err
	}
	out := make(map[string]int, len(rows))
	for _, p := range rows {
		out[p.Provider] = p.N
	}
	return out, nil
}

func (r *UsageRepo) find(q *gorm.DB) ([]domain.AgentUsage, error) {
	var rows []agentUsageRow
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	return mapRows(rows, func(u agentUsageRow) domain.AgentUsage { return domain.AgentUsage(u) }), nil
}
