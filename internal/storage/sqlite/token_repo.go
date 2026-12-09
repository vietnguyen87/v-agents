package sqlite

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/storage"
)

// TokenRepo implements security.TokenRepository on the client_tokens table.
type TokenRepo struct{ db *gorm.DB }

func NewTokenRepo(db *gorm.DB) *TokenRepo { return &TokenRepo{db: db} }

func (r *TokenRepo) Insert(ctx context.Context, t domain.ClientToken) error {
	row := storage.ClientToken(t)
	return conn(ctx, r.db).Create(&row).Error
}

func (r *TokenRepo) CountActive(ctx context.Context) (int64, error) {
	var n int64
	err := conn(ctx, r.db).Model(&storage.ClientToken{}).Where("revoked_at IS NULL").Count(&n).Error
	return n, err
}

func (r *TokenRepo) List(ctx context.Context) ([]domain.ClientToken, error) {
	var rows []storage.ClientToken
	if err := conn(ctx, r.db).Order("created_at").Find(&rows).Error; err != nil {
		return nil, err
	}
	return mapRows(rows, func(t storage.ClientToken) domain.ClientToken { return domain.ClientToken(t) }), nil
}

func (r *TokenRepo) ActiveByID(ctx context.Context, id string) (domain.ClientToken, bool, error) {
	return r.active(ctx, "id = ? AND revoked_at IS NULL", id)
}

func (r *TokenRepo) ActiveByHash(ctx context.Context, hash string) (domain.ClientToken, bool, error) {
	return r.active(ctx, "token_hash = ? AND revoked_at IS NULL", hash)
}

func (r *TokenRepo) active(ctx context.Context, where string, arg string) (domain.ClientToken, bool, error) {
	var row storage.ClientToken
	err := conn(ctx, r.db).First(&row, where, arg).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.ClientToken{}, false, nil
	}
	if err != nil {
		return domain.ClientToken{}, false, err
	}
	return domain.ClientToken(row), true, nil
}

func (r *TokenRepo) Revoke(ctx context.Context, id string, at time.Time) (bool, error) {
	res := conn(ctx, r.db).Model(&storage.ClientToken{}).Where("id = ? AND revoked_at IS NULL", id).
		Update("revoked_at", at)
	return res.RowsAffected > 0, res.Error
}

func (r *TokenRepo) TouchLastUsed(ctx context.Context, id string, at time.Time) error {
	return conn(ctx, r.db).Model(&storage.ClientToken{}).Where("id = ?", id).Update("last_used_at", at).Error
}
