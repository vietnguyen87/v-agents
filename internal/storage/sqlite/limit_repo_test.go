package sqlite

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// Each window keeps its newest reading: an older or equal reading is ignored, a window the
// new reading lacks keeps its stored value, providers are apart, windows come back shortest
// first, and the readings survive reopening the database.
func TestLimitRepoNewestReadingPerWindow(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "w.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	repo := NewLimitRepo(db)
	t0 := time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC)
	week := domain.PlanLimit{Window: "secondary", UsedPercent: 2, WindowMinutes: 10080, ResetsAt: t0.Add(72 * time.Hour), ObservedAt: t0}
	five := domain.PlanLimit{Window: "primary", UsedPercent: 12, WindowMinutes: 300, ResetsAt: t0.Add(2 * time.Hour), ObservedAt: t0}
	if err := repo.Save(ctx, "codex", []domain.PlanLimit{week, five}); err != nil {
		t.Fatal(err)
	}
	newer := five
	newer.UsedPercent, newer.ObservedAt = 20, t0.Add(time.Minute)
	if err := repo.Save(ctx, "codex", []domain.PlanLimit{newer}); err != nil {
		t.Fatal(err)
	}
	older := five
	older.UsedPercent, older.ObservedAt = 99, t0.Add(-time.Minute)
	same := week
	same.UsedPercent = 77
	if err := repo.Save(ctx, "codex", []domain.PlanLimit{older, same}); err != nil {
		t.Fatal(err)
	}
	claude := domain.PlanLimit{Window: "five_hour", UsedPercent: 40, WindowMinutes: 300, ResetsAt: t0.Add(time.Hour), ObservedAt: t0}
	if err := repo.Save(ctx, "claude", []domain.PlanLimit{claude}); err != nil {
		t.Fatal(err)
	}

	db2, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := NewLimitRepo(db2).Latest(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]domain.PlanLimit{"codex": {newer, week}, "claude": {claude}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("latest = %+v\nwant     %+v", got, want)
	}
}

// A stored value that is not valid JSON is skipped, not an error, and the next reading
// replaces it.
func TestLimitRepoSkipsBrokenValue(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	if err := db.Create(&settingRow{Key: "usage.limits.codex", Value: "{", UpdatedAt: time.Now().UTC()}).Error; err != nil {
		t.Fatal(err)
	}
	repo := NewLimitRepo(db)
	if got, err := repo.Latest(ctx); err != nil || len(got) != 0 {
		t.Fatalf("latest = %v, %v; want nothing", got, err)
	}
	l := domain.PlanLimit{Window: "primary", UsedPercent: 1, WindowMinutes: 300, ResetsAt: time.Unix(1797746312, 0).UTC(), ObservedAt: time.Unix(1797740000, 0).UTC()}
	if err := repo.Save(ctx, "codex", []domain.PlanLimit{l}); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.Latest(ctx); len(got["codex"]) != 1 || got["codex"][0] != l {
		t.Fatalf("latest = %+v", got)
	}
}
