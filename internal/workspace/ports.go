package workspace

import (
	"context"
	"errors"

	"personal-ai-workspace/internal/domain"
)

// ErrRepositoryExists refuses a repository whose name or path is already registered.
var ErrRepositoryExists = errors.New("a repository with this name or path is already registered")

// RepositoryStore keeps registered repositories. It joins the transaction carried in ctx.
type RepositoryStore interface {
	// Insert stores r, or returns ErrRepositoryExists when its name or path is taken.
	Insert(ctx context.Context, r domain.Repository) error
	// List returns every repository sorted by name.
	List(ctx context.Context) ([]domain.Repository, error)
	// Find returns the repository whose ID or name is idOrName; ok is false when none is.
	Find(ctx context.Context, idOrName string) (r domain.Repository, ok bool, err error)
}
