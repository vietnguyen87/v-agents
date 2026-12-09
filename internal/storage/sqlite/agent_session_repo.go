package sqlite

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/storage"
)

// AgentSessionRepo implements task.SessionStore on the agent_sessions table.
type AgentSessionRepo struct{ db *gorm.DB }

func NewAgentSessionRepo(db *gorm.DB) *AgentSessionRepo { return &AgentSessionRepo{db: db} }

func (r *AgentSessionRepo) Insert(ctx context.Context, s domain.AgentSession) error {
	row := storage.AgentSession(s)
	return conn(ctx, r.db).Create(&row).Error
}

func (r *AgentSessionRepo) Get(ctx context.Context, id string) (domain.AgentSession, bool, error) {
	var row storage.AgentSession
	err := conn(ctx, r.db).First(&row, "id = ?", id).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return domain.AgentSession{}, false, nil
	}
	if err != nil {
		return domain.AgentSession{}, false, err
	}
	return domain.AgentSession(row), true, nil
}

func (r *AgentSessionRepo) List(ctx context.Context, activeOnly bool, limit int) ([]domain.AgentSession, error) {
	q := conn(ctx, r.db).Model(&storage.AgentSession{})
	if activeOnly {
		q = q.Where("state IN ?", []domain.SessionState{domain.SessionActive, domain.SessionExited})
	}
	var rows []storage.AgentSession
	if err := q.Order("created_at DESC").Limit(limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	return mapRows(rows, func(s storage.AgentSession) domain.AgentSession { return domain.AgentSession(s) }), nil
}

func (r *AgentSessionRepo) SetState(ctx context.Context, id string, state domain.SessionState, at time.Time) error {
	updates := map[string]any{"state": state, "updated_at": at}
	if state == domain.SessionEnded || state == domain.SessionLost {
		updates["ended_at"] = at
	}
	return conn(ctx, r.db).Model(&storage.AgentSession{}).Where("id = ?", id).Updates(updates).Error
}

func (r *AgentSessionRepo) SetProviderSessionID(ctx context.Context, id, providerSessionID string) error {
	return conn(ctx, r.db).Model(&storage.AgentSession{}).Where("id = ?", id).
		Update("provider_session_id", providerSessionID).Error
}
