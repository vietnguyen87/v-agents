package sqlite

import (
	"context"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/storage"
)

// UsageRepo implements usage.Repository on the agent_usage table.
type UsageRepo struct{ db *gorm.DB }

func NewUsageRepo(db *gorm.DB) *UsageRepo { return &UsageRepo{db: db} }

// Upsert relies on the unique (task_id, session_id) index.
func (r *UsageRepo) Upsert(ctx context.Context, u domain.AgentUsage) error {
	row := storage.AgentUsage(u)
	return conn(ctx, r.db).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "task_id"}, {Name: "session_id"}},
		DoUpdates: clause.AssignmentColumns([]string{"input_tokens", "output_tokens", "cache_read_tokens",
			"cache_creation_tokens", "cost_usd", "source", "updated_at"}),
	}).Create(&row).Error
}

func (r *UsageRepo) UpdatedSince(ctx context.Context, since time.Time) ([]domain.AgentUsage, error) {
	q := conn(ctx, r.db).Model(&storage.AgentUsage{})
	if !since.IsZero() {
		q = q.Where("updated_at >= ?", since)
	}
	return r.find(q.Order("id"))
}

func (r *UsageRepo) ForTask(ctx context.Context, taskID string) ([]domain.AgentUsage, error) {
	return r.find(conn(ctx, r.db).Where("task_id = ?", taskID))
}

func (r *UsageRepo) find(q *gorm.DB) ([]domain.AgentUsage, error) {
	var rows []storage.AgentUsage
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	return mapRows(rows, func(u storage.AgentUsage) domain.AgentUsage { return domain.AgentUsage(u) }), nil
}
