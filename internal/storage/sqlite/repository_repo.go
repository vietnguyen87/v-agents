package sqlite

import (
	"context"
	"errors"
	"strings"

	"gorm.io/gorm"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/workspace"
)

// RepositoryRepo implements workspace.RepositoryStore on the repositories table.
type RepositoryRepo struct{ db *gorm.DB }

func NewRepositoryRepo(db *gorm.DB) *RepositoryRepo { return &RepositoryRepo{db: db} }

// Insert maps a unique-constraint failure (name or path taken) to
// workspace.ErrRepositoryExists.
func (r *RepositoryRepo) Insert(ctx context.Context, repo domain.Repository) error {
	row := storage.Repository(repo)
	err := conn(ctx, r.db).Create(&row).Error
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return workspace.ErrRepositoryExists
	}
	return err
}

func (r *RepositoryRepo) List(ctx context.Context) ([]domain.Repository, error) {
	var rows []storage.Repository
	if err := conn(ctx, r.db).Order("name").Find(&rows).Error; err != nil {
		return nil, err
	}
	return mapRows(rows, func(x storage.Repository) domain.Repository { return domain.Repository(x) }), nil
}

func (r *RepositoryRepo) Find(ctx context.Context, idOrName string) (domain.Repository, bool, error) {
	var row storage.Repository
	err := conn(ctx, r.db).Where("id = ? OR name = ?", idOrName, idOrName).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.Repository{}, false, nil
	}
	if err != nil {
		return domain.Repository{}, false, err
	}
	return domain.Repository(row), true, nil
}
