package sqlite

import (
	"context"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// CheckRunRepo implements task.CheckStore on the check_runs table.
type CheckRunRepo struct{ db *gorm.DB }

func NewCheckRunRepo(db *gorm.DB) *CheckRunRepo { return &CheckRunRepo{db: db} }

// InsertNew relies on the unique index on (task_id, ref): a run
// read again from a transcript is not stored twice.
func (r *CheckRunRepo) InsertNew(ctx context.Context, c domain.CheckRun) (bool, error) {
	row := checkRunRow(c)
	if row.Source == "" {
		row.Source = domain.CheckSourceAgent // the column's default: rows from before hostd ran checks
	}
	res := conn(ctx, r.db).Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
	return res.RowsAffected == 1, res.Error
}

func (r *CheckRunRepo) KeepNewest(ctx context.Context, taskID string, n int) error {
	return conn(ctx, r.db).Exec(`DELETE FROM check_runs WHERE task_id = ? AND id NOT IN
		(SELECT id FROM check_runs WHERE task_id = ? ORDER BY created_at DESC LIMIT ?)`, taskID, taskID, n).Error
}

func (r *CheckRunRepo) Recent(ctx context.Context, taskID string, limit int) ([]domain.CheckRun, error) {
	var rows []checkRunRow
	if err := conn(ctx, r.db).Where("task_id = ?", taskID).Order("created_at DESC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	return mapRows(rows, func(c checkRunRow) domain.CheckRun { return domain.CheckRun(c) }), nil
}
