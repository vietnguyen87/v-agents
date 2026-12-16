package security

import (
	"context"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// TokenRepository keeps client tokens. It joins the transaction carried in ctx.
type TokenRepository interface {
	Insert(ctx context.Context, t domain.ClientToken) error
	// CountActive returns the number of tokens that are not revoked.
	CountActive(ctx context.Context) (int64, error)
	// List returns every token, oldest first.
	List(ctx context.Context) ([]domain.ClientToken, error)
	// ActiveByID returns the unrevoked token with id; ok is false when there is none.
	ActiveByID(ctx context.Context, id string) (t domain.ClientToken, ok bool, err error)
	// ActiveByHash returns the unrevoked token whose secret hashes to hash.
	ActiveByHash(ctx context.Context, hash string) (t domain.ClientToken, ok bool, err error)
	// Revoke sets revoked_at on the unrevoked token id and reports whether one changed.
	Revoke(ctx context.Context, id string, at time.Time) (bool, error)
	TouchLastUsed(ctx context.Context, id string, at time.Time) error
}

// AuditRepository keeps audit entries. It joins the transaction carried in ctx.
type AuditRepository interface {
	Insert(ctx context.Context, l domain.AuditLog) error
	// Recent returns at most limit entries, newest first.
	Recent(ctx context.Context, limit int) ([]domain.AuditLog, error)
}
