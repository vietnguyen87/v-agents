package sqlite

import (
	"context"
	"slices"
	"time"

	"gorm.io/gorm"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

// EventStore implements event.Store on the events table.
type EventStore struct{ db *gorm.DB }

func NewEventStore(db *gorm.DB) *EventStore { return &EventStore{db: db} }

func (s *EventStore) NextSessionSeq(ctx context.Context, sessionID string) (int64, error) {
	var last int64
	err := conn(ctx, s.db).Raw(`SELECT COALESCE(MAX(session_seq), 0) FROM events WHERE session_id = ?`, sessionID).
		Scan(&last).Error
	return last + 1, err
}

func (s *EventStore) Append(ctx context.Context, e *domain.Event) error {
	row := eventRow(*e)
	if err := conn(ctx, s.db).Create(&row).Error; err != nil {
		return err
	}
	e.Seq = row.Seq
	return nil
}

func (s *EventStore) Query(ctx context.Context, q event.Query) ([]domain.Event, error) {
	tx := conn(ctx, s.db).Model(&eventRow{}).Where("seq > ?", q.SinceSeq)
	if q.TaskID != "" {
		tx = tx.Where("task_id = ?", q.TaskID)
	}
	if q.SessionID != "" {
		tx = tx.Where("session_id = ?", q.SessionID)
	}
	if len(q.Types) > 0 {
		tx = tx.Where("type IN ?", q.Types)
	}
	var rows []eventRow
	order := "seq ASC"
	if q.Latest {
		order = "seq DESC"
	}
	if err := tx.Order(order).Limit(q.Limit).Find(&rows).Error; err != nil {
		return nil, err
	}
	if q.Latest {
		slices.Reverse(rows)
	}
	return mapRows(rows, func(r eventRow) domain.Event { return domain.Event(r) }), nil
}

func (s *EventStore) LatestSeq(ctx context.Context) (int64, error) {
	var v int64
	err := conn(ctx, s.db).Raw(`SELECT COALESCE(MAX(seq), 0) FROM events`).Scan(&v).Error
	return v, err
}

func (s *EventStore) DeleteBefore(ctx context.Context, cutoff time.Time) error {
	return conn(ctx, s.db).Where("created_at < ?", cutoff).Delete(&eventRow{}).Error
}

// mapRows converts stored rows to domain values.
func mapRows[R, D any](rows []R, f func(R) D) []D {
	out := make([]D, len(rows))
	for i, r := range rows {
		out[i] = f(r)
	}
	return out
}
