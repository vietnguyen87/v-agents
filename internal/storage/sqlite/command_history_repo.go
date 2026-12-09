package sqlite

import (
	"context"

	"gorm.io/gorm"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/storage"
)

// CommandHistoryRepo implements command.HistoryRepository on the command_history table.
type CommandHistoryRepo struct{ db *gorm.DB }

func NewCommandHistoryRepo(db *gorm.DB) *CommandHistoryRepo { return &CommandHistoryRepo{db: db} }

func (r *CommandHistoryRepo) Insert(ctx context.Context, h domain.CommandHistory) error {
	row := storage.CommandHistory(h)
	return conn(ctx, r.db).Create(&row).Error
}

func (r *CommandHistoryRepo) Recent(ctx context.Context, limit int) ([]domain.CommandHistory, error) {
	var rows []storage.CommandHistory
	if err := conn(ctx, r.db).Order("id DESC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	return mapRows(rows, func(h storage.CommandHistory) domain.CommandHistory { return domain.CommandHistory(h) }), nil
}
