package sqlite

import (
	"context"
	"time"

	"gorm.io/gorm"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/storage"
)

// PushSubscriptionRepo implements notification.SubscriptionRepository on the
// push_subscriptions table.
type PushSubscriptionRepo struct{ db *gorm.DB }

func NewPushSubscriptionRepo(db *gorm.DB) *PushSubscriptionRepo { return &PushSubscriptionRepo{db: db} }

func (r *PushSubscriptionRepo) ByEndpoint(ctx context.Context, endpoint string) (domain.PushSubscription, bool, error) {
	var row storage.PushSubscription
	err := conn(ctx, r.db).Where("endpoint = ?", endpoint).Limit(1).Find(&row).Error
	return domain.PushSubscription(row), err == nil && row.ID != "", err
}

func (r *PushSubscriptionRepo) Save(ctx context.Context, s domain.PushSubscription) error {
	row := storage.PushSubscription(s)
	return conn(ctx, r.db).Save(&row).Error
}

func (r *PushSubscriptionRepo) KeepNewest(ctx context.Context, tokenID string, n int) error {
	db := conn(ctx, r.db)
	var keep []string
	if err := db.Model(&storage.PushSubscription{}).Where("token_id = ?", tokenID).
		Order("created_at DESC").Order("id DESC").Limit(n).Pluck("id", &keep).Error; err != nil {
		return err
	}
	return db.Where("token_id = ? AND id NOT IN ?", tokenID, keep).Delete(&storage.PushSubscription{}).Error
}

func (r *PushSubscriptionRepo) DeleteUnusable(ctx context.Context, keyHash string) error {
	return conn(ctx, r.db).
		Where("key_hash <> ? OR token_id NOT IN (SELECT id FROM client_tokens WHERE revoked_at IS NULL)", keyHash).
		Delete(&storage.PushSubscription{}).Error
}

func (r *PushSubscriptionRepo) WithKey(ctx context.Context, keyHash string) ([]domain.PushSubscription, error) {
	var rows []storage.PushSubscription
	if err := conn(ctx, r.db).Where("key_hash = ?", keyHash).Find(&rows).Error; err != nil {
		return nil, err
	}
	return mapRows(rows, func(s storage.PushSubscription) domain.PushSubscription { return domain.PushSubscription(s) }), nil
}

func (r *PushSubscriptionRepo) Owned(ctx context.Context, tokenID, endpoint string) (domain.PushSubscription, bool, error) {
	var row storage.PushSubscription
	err := conn(ctx, r.db).Where("token_id = ? AND endpoint = ?", tokenID, endpoint).Limit(1).Find(&row).Error
	return domain.PushSubscription(row), err == nil && row.ID != "", err
}

func (r *PushSubscriptionRepo) DeleteOwned(ctx context.Context, tokenID, endpoint string) (bool, error) {
	res := conn(ctx, r.db).Where("token_id = ? AND endpoint = ?", tokenID, endpoint).Delete(&storage.PushSubscription{})
	return res.RowsAffected > 0, res.Error
}

func (r *PushSubscriptionRepo) Delete(ctx context.Context, id string) error {
	return conn(ctx, r.db).Delete(&storage.PushSubscription{}, "id = ?", id).Error
}

func (r *PushSubscriptionRepo) RecordSuccess(ctx context.Context, id string, at time.Time) error {
	return conn(ctx, r.db).Model(&storage.PushSubscription{}).Where("id = ?", id).
		Updates(map[string]any{"last_success_at": at, "last_error": "", "last_error_at": nil}).Error
}

func (r *PushSubscriptionRepo) RecordError(ctx context.Context, id, msg string, at time.Time) error {
	return conn(ctx, r.db).Model(&storage.PushSubscription{}).Where("id = ?", id).
		Updates(map[string]any{"last_error": msg, "last_error_at": at}).Error
}
