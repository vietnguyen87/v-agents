package sqlite

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"personal-ai-workspace/internal/approval"
	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/storage"
)

// ApprovalRepo implements approval.Repository on the approval_requests table.
type ApprovalRepo struct{ db *gorm.DB }

func NewApprovalRepo(db *gorm.DB) *ApprovalRepo { return &ApprovalRepo{db: db} }

func (r *ApprovalRepo) Insert(ctx context.Context, a domain.ApprovalRequest) error {
	row := storage.ApprovalRequest(a)
	return conn(ctx, r.db).Create(&row).Error
}

func (r *ApprovalRepo) Get(ctx context.Context, id string) (domain.ApprovalRequest, bool, error) {
	var row storage.ApprovalRequest
	err := conn(ctx, r.db).First(&row, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.ApprovalRequest{}, false, nil
	}
	if err != nil {
		return domain.ApprovalRequest{}, false, err
	}
	return domain.ApprovalRequest(row), true, nil
}

// SetStatus is one conditional UPDATE, so the database decides which concurrent call wins.
func (r *ApprovalRepo) SetStatus(ctx context.Context, id string, from, to domain.ApprovalStatus, note string, at time.Time) (bool, error) {
	res := conn(ctx, r.db).Model(&storage.ApprovalRequest{}).Where("id = ? AND status = ?", id, from).
		Updates(map[string]any{"status": to, "decision_note": note, "decided_at": at})
	return res.RowsAffected == 1, res.Error
}

func (r *ApprovalRepo) ExpireAllPending(ctx context.Context, note string, at time.Time) (int64, error) {
	res := conn(ctx, r.db).Model(&storage.ApprovalRequest{}).Where("status = ?", domain.ApprovalPending).
		Updates(map[string]any{"status": domain.ApprovalExpired, "decision_note": note, "decided_at": at})
	return res.RowsAffected, res.Error
}

func (r *ApprovalRepo) PendingForTask(ctx context.Context, taskID string) ([]domain.ApprovalRequest, error) {
	return r.find(conn(ctx, r.db).Where("task_id = ? AND status = ?", taskID, domain.ApprovalPending).
		Order("created_at ASC"))
}

func (r *ApprovalRepo) List(ctx context.Context, f approval.Filter) ([]domain.ApprovalRequest, error) {
	q := conn(ctx, r.db).Model(&storage.ApprovalRequest{})
	if f.Status != "" {
		q = q.Where("status = ?", f.Status)
	}
	if f.TaskID != "" {
		q = q.Where("task_id = ?", f.TaskID)
	}
	return r.find(q.Order("created_at DESC").Limit(f.Limit))
}

func (r *ApprovalRepo) ByIDs(ctx context.Context, ids []string) ([]domain.ApprovalRequest, error) {
	return r.find(conn(ctx, r.db).Where("id IN ?", ids))
}

func (r *ApprovalRepo) find(q *gorm.DB) ([]domain.ApprovalRequest, error) {
	var rows []storage.ApprovalRequest
	if err := q.Find(&rows).Error; err != nil {
		return nil, err
	}
	return mapRows(rows, func(a storage.ApprovalRequest) domain.ApprovalRequest { return domain.ApprovalRequest(a) }), nil
}
