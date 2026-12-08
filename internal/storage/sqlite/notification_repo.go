package sqlite

import (
	"context"
	"time"

	"gorm.io/gorm"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/notification"
	"personal-ai-workspace/internal/storage"
)

// NotificationRepo implements notification.Repository on the notifications table.
type NotificationRepo struct{ db *gorm.DB }

func NewNotificationRepo(db *gorm.DB) *NotificationRepo { return &NotificationRepo{db: db} }

func (r *NotificationRepo) Insert(ctx context.Context, n domain.Notification) error {
	row := storage.Notification(n)
	return conn(ctx, r.db).Create(&row).Error
}

func (r *NotificationRepo) Get(ctx context.Context, id string) (domain.Notification, error) {
	var row storage.Notification
	if err := conn(ctx, r.db).First(&row, "id = ?", id).Error; err != nil {
		return domain.Notification{}, err
	}
	return domain.Notification(row), nil
}

func (r *NotificationRepo) List(ctx context.Context, f notification.Filter) ([]domain.Notification, error) {
	tx := conn(ctx, r.db).Model(&storage.Notification{}).Where("event_seq > ?", f.SinceSeq)
	if f.UnreadOnly {
		tx = tx.Where("read_at IS NULL")
	}
	if f.Type != "" {
		tx = tx.Where("type = ?", f.Type)
	}
	if f.Severity != "" {
		tx = tx.Where("severity = ?", f.Severity)
	}
	if f.TaskID != "" {
		tx = tx.Where("task_id = ?", f.TaskID)
	}
	var rows []storage.Notification
	if err := tx.Order("event_seq DESC").Limit(f.Limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	return mapRows(rows, func(n storage.Notification) domain.Notification { return domain.Notification(n) }), nil
}

// LatestDetails runs one query for the whole id list.
func (r *NotificationRepo) LatestDetails(ctx context.Context, taskIDs []string, typ string) (map[string]string, error) {
	var rows []struct{ TaskID, Detail string }
	err := conn(ctx, r.db).Raw(`SELECT n.task_id, n.detail FROM notifications n
		JOIN (SELECT task_id, MAX(event_seq) AS seq FROM notifications
		      WHERE type = ? AND detail <> '' AND task_id IN ? GROUP BY task_id) last
		  ON n.task_id = last.task_id AND n.event_seq = last.seq
		WHERE n.type = ?`, typ, taskIDs, typ).Scan(&rows).Error
	if err != nil {
		return nil, err
	}
	out := make(map[string]string, len(rows))
	for _, row := range rows {
		out[row.TaskID] = row.Detail
	}
	return out, nil
}

func (r *NotificationRepo) MaxSeqs(ctx context.Context, taskIDs, types []string) ([]notification.TypeSeq, error) {
	var rows []notification.TypeSeq
	err := conn(ctx, r.db).Raw(`SELECT task_id, type, MAX(event_seq) AS seq FROM notifications
		WHERE task_id IN ? AND type IN ? GROUP BY task_id, type`, taskIDs, types).Scan(&rows).Error
	return rows, err
}

func (r *NotificationRepo) CountUnread(ctx context.Context) (int64, error) {
	var c int64
	err := conn(ctx, r.db).Model(&storage.Notification{}).Where("read_at IS NULL").Count(&c).Error
	return c, err
}

func (r *NotificationRepo) MarkRead(ctx context.Context, s notification.ReadScope, at time.Time) (int64, error) {
	q := conn(ctx, r.db).Model(&storage.Notification{}).Where("read_at IS NULL")
	if s.ID != "" {
		q = q.Where("id = ?", s.ID)
	}
	if s.TaskID != "" {
		q = q.Where("task_id = ?", s.TaskID)
	}
	if s.Type != "" {
		q = q.Where("type = ?", s.Type)
	}
	res := q.Update("read_at", at)
	return res.RowsAffected, res.Error
}

func (r *NotificationRepo) DeleteReadBefore(ctx context.Context, cutoff time.Time) error {
	return conn(ctx, r.db).Where("created_at < ? AND read_at IS NOT NULL", cutoff).
		Delete(&storage.Notification{}).Error
}
