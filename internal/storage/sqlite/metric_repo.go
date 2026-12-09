package sqlite

import (
	"context"
	"time"

	"gorm.io/gorm"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/storage"
)

// MetricRepo implements resource.MetricRepository on the host_metrics table.
type MetricRepo struct{ db *gorm.DB }

func NewMetricRepo(db *gorm.DB) *MetricRepo { return &MetricRepo{db: db} }

func (r *MetricRepo) Insert(ctx context.Context, m domain.HostMetric) error {
	row := storage.HostMetric(m)
	return conn(ctx, r.db).Create(&row).Error
}

func (r *MetricRepo) Recent(ctx context.Context, since time.Time, limit int) ([]domain.HostMetric, error) {
	var rows []storage.HostMetric
	err := conn(ctx, r.db).Where("created_at >= ?", since).Order("id DESC").Limit(limit).Find(&rows).Error
	if err != nil {
		return nil, err
	}
	return mapRows(rows, func(m storage.HostMetric) domain.HostMetric { return domain.HostMetric(m) }), nil
}

func (r *MetricRepo) DeleteBefore(ctx context.Context, cutoff time.Time) error {
	return conn(ctx, r.db).Where("created_at < ?", cutoff).Delete(&storage.HostMetric{}).Error
}
