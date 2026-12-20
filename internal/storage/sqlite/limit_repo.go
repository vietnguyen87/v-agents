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

// Save merges limits into the stored windows: a window is replaced only by a newer
// reading. Nothing is written when no window changed.
func (r *LimitRepo) Save(ctx context.Context, provider string, limits []domain.PlanLimit) error {
	return conn(ctx, r.db).Transaction(func(tx *gorm.DB) error {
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
			case l.ObservedAt.After(stored[i].ObservedAt):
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
