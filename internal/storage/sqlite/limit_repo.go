package sqlite

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// LimitRepo implements usage.LimitStore in application_settings: one row per provider,
// key "usage.limits.<provider>", value a JSON list of windows. Numbers only.
type LimitRepo struct{ db *gorm.DB }

func NewLimitRepo(db *gorm.DB) *LimitRepo { return &LimitRepo{db: db} }

const limitKeyPrefix = "usage.limits."

type planLimitJSON struct {
	Window        string    `json:"window"`
	UsedPercent   float64   `json:"used_percent"`
	WindowMinutes int       `json:"window_minutes"`
	ResetsAt      time.Time `json:"resets_at"`
	ObservedAt    time.Time `json:"observed_at"`
}

// Save merges limits into the stored windows: a window is replaced only by a newer reading
// (newerReading). Nothing is written when no window changed. moved reports whether a window
// was added or its percentage or reset time changed; a newer observation of the same numbers
// is written but does not move.
func (r *LimitRepo) Save(ctx context.Context, provider string, limits []domain.PlanLimit) (moved bool, err error) {
	err = conn(ctx, r.db).Transaction(func(tx *gorm.DB) error {
		moved = false // a retried transaction starts over
		var row settingRow
		err := tx.Where("key = ?", limitKeyPrefix+provider).Take(&row).Error
		if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
			return err
		}
		stored := decodeLimits(row.Value)
		changed := false
		for _, l := range limits {
			i := slices.IndexFunc(stored, func(s domain.PlanLimit) bool { return s.Window == l.Window })
			switch {
			case i < 0:
				stored = append(stored, l)
				moved = true
			case newerReading(l, stored[i]):
				if l.UsedPercent != stored[i].UsedPercent || !l.ResetsAt.Equal(stored[i].ResetsAt) {
					moved = true
				}
				stored[i] = l
			default:
				continue
			}
			changed = true
		}
		if !changed {
			return nil
		}
		sortLimits(stored)
		out := make([]planLimitJSON, len(stored))
		for i, l := range stored {
			out[i] = planLimitJSON(l)
		}
		raw, err := json.Marshal(out)
		if err != nil {
			return err
		}
		return tx.Save(&settingRow{Key: limitKeyPrefix + provider, Value: string(raw)}).Error
	})
	if err != nil {
		return false, err
	}
	return moved, nil
}

// Latest returns every provider's stored windows; a value that does not parse is skipped.
func (r *LimitRepo) Latest(ctx context.Context) (map[string][]domain.PlanLimit, error) {
	var rows []settingRow
	if err := conn(ctx, r.db).Where("key LIKE ?", limitKeyPrefix+"%").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := map[string][]domain.PlanLimit{}
	for _, row := range rows {
		if ls := decodeLimits(row.Value); len(ls) > 0 {
			out[strings.TrimPrefix(row.Key, limitKeyPrefix)] = ls
		}
	}
	return out, nil
}

// decodeLimits parses a stored value; "" or a broken value gives no windows.
func decodeLimits(value string) []domain.PlanLimit {
	var in []planLimitJSON
	if value == "" || json.Unmarshal([]byte(value), &in) != nil {
		return nil
	}
	out := make([]domain.PlanLimit, len(in))
	for i, l := range in {
		out[i] = domain.PlanLimit(l)
	}
	sortLimits(out)
	return out
}

// sortLimits orders windows shortest first.
func sortLimits(ls []domain.PlanLimit) {
	slices.SortFunc(ls, func(a, b domain.PlanLimit) int {
		return cmp.Or(cmp.Compare(a.WindowMinutes, b.WindowMinutes), cmp.Compare(a.Window, b.Window))
	})
}

// newerReading reports whether l should replace the stored reading s of the same window. It
// must be observed later, and not belong to an earlier window (an earlier reset time). Within
// one window usage only rises, so a lower percentage observed later is an old reading reported
// late, such as an idle Claude session redrawing its status line, and is not kept.
func newerReading(l, s domain.PlanLimit) bool {
	switch {
	case !l.ObservedAt.After(s.ObservedAt), l.ResetsAt.Before(s.ResetsAt):
		return false
	case l.ResetsAt.Equal(s.ResetsAt):
		return l.UsedPercent >= s.UsedPercent
	}
	return true // the next window
}
