package sqlite

import (
	"context"

	"gorm.io/gorm"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/storage"
)

// AuditRepo implements security.AuditRepository on the audit_logs table.
type AuditRepo struct{ db *gorm.DB }

func NewAuditRepo(db *gorm.DB) *AuditRepo { return &AuditRepo{db: db} }

func (r *AuditRepo) Insert(ctx context.Context, l domain.AuditLog) error {
	row := storage.AuditLog(l)
	return conn(ctx, r.db).Create(&row).Error
}

func (r *AuditRepo) Recent(ctx context.Context, limit int) ([]domain.AuditLog, error) {
	var rows []storage.AuditLog
	if err := conn(ctx, r.db).Order("id DESC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	return mapRows(rows, func(l storage.AuditLog) domain.AuditLog { return domain.AuditLog(l) }), nil
}
