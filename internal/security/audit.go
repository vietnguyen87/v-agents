package security

import (
	"context"
	"log/slog"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// Auditor records security-relevant actions (auth, task transitions, tool execution,
// approval decisions) with secrets redacted.
type Auditor struct {
	repo AuditRepository
	now  domain.Clock
	log  *slog.Logger
}

func NewAuditor(repo AuditRepository, now domain.Clock, log *slog.Logger) *Auditor {
	return &Auditor{repo: repo, now: now, log: log}
}

// Record stores one audit entry. Failures are logged, never fatal to the caller. The
// entry describes something that already happened, so a cancelled ctx (a client that
// disconnected) does not drop it; a transaction carried in ctx is still joined.
func (a *Auditor) Record(ctx context.Context, actor, action, target, detail string) {
	if a == nil {
		return
	}
	rec := domain.AuditLog{Actor: actor, Action: action, Target: target, Detail: Redact(detail), CreatedAt: a.now()}
	if err := a.repo.Insert(context.WithoutCancel(ctx), rec); err != nil && a.log != nil {
		a.log.Error("audit write failed", "action", action, "err", err)
	}
}

// Recent returns the newest audit entries first.
func (a *Auditor) Recent(ctx context.Context, limit int) ([]domain.AuditLog, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	return a.repo.Recent(ctx, limit)
}
