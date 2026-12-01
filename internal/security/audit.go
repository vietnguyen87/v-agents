package security

import (
	"log/slog"
	"time"

	"gorm.io/gorm"

	"personal-ai-workspace/internal/storage"
)

// Auditor records security-relevant actions (auth, task transitions, tool execution,
// approval decisions) with secrets redacted.
type Auditor struct {
	db  *gorm.DB
	log *slog.Logger
}

func NewAuditor(db *gorm.DB, log *slog.Logger) *Auditor { return &Auditor{db: db, log: log} }

// Record stores one audit entry. Failures are logged, never fatal to the caller.
func (a *Auditor) Record(actor, action, target, detail string) {
	if a == nil {
		return
	}
	rec := storage.AuditLog{Actor: actor, Action: action, Target: target, Detail: Redact(detail), CreatedAt: time.Now().UTC()}
	if err := a.db.Create(&rec).Error; err != nil && a.log != nil {
		a.log.Error("audit write failed", "action", action, "err", err)
	}
}

// Recent returns the newest audit entries first.
func (a *Auditor) Recent(limit int) ([]storage.AuditLog, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	var out []storage.AuditLog
	return out, a.db.Order("id DESC").Limit(limit).Find(&out).Error
}
