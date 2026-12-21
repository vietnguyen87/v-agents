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
	if _, err := repo.Save(ctx, "codex", []domain.PlanLimit{week, five}); err != nil {
		t.Fatal(err)
	}
	newer := five
	newer.UsedPercent, newer.ObservedAt = 20, t0.Add(time.Minute)
	if _, err := repo.Save(ctx, "codex", []domain.PlanLimit{newer}); err != nil {
		t.Fatal(err)
	}
	older := five
	older.UsedPercent, older.ObservedAt = 99, t0.Add(-time.Minute)
	same := week
	same.UsedPercent = 77
	if _, err := repo.Save(ctx, "codex", []domain.PlanLimit{older, same}); err != nil {
		t.Fatal(err)
	}
	claude := domain.PlanLimit{Window: "five_hour", UsedPercent: 40, WindowMinutes: 300, ResetsAt: t0.Add(time.Hour), ObservedAt: t0}
	if _, err := repo.Save(ctx, "claude", []domain.PlanLimit{claude}); err != nil {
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
	if _, err := repo.Save(ctx, "codex", []domain.PlanLimit{l}); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.Latest(ctx); len(got["codex"]) != 1 || got["codex"][0] != l {
		t.Fatalf("latest = %+v", got)
	}
}

// Within one window (same reset time) usage only rises, so a newer reading with a lower
// percentage is an older reading reported late (an idle Claude session redrawing its status
// line) and is not kept; nor is a reading of an earlier window. A reading of the next window
// replaces the stored one even when its percentage is lower.
func TestLimitRepoKeepsTheHighestReadingOfAWindow(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	repo := NewLimitRepo(db)
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	reset := t0.Add(3 * time.Hour)
	save := func(used float64, resets, seen time.Time) {
		t.Helper()
		if _, err := repo.Save(ctx, "claude", []domain.PlanLimit{{Window: "five_hour", UsedPercent: used, WindowMinutes: 300, ResetsAt: resets, ObservedAt: seen}}); err != nil {
			t.Fatal(err)
		}
	}
	latest := func() domain.PlanLimit {
		t.Helper()
		got, err := repo.Latest(ctx)
		if err != nil || len(got["claude"]) != 1 {
			t.Fatalf("latest %v %v", got, err)
		}
		return got["claude"][0]
	}
	save(40, reset, t0)
	save(9, reset, t0.Add(time.Minute)) // idle session, same window
	if l := latest(); l.UsedPercent != 40 {
		t.Fatalf("kept %v%%, want 40 (a late lower reading of the same window)", l.UsedPercent)
	}
	save(45, reset, t0.Add(2*time.Minute))
	if l := latest(); l.UsedPercent != 45 || !l.ObservedAt.Equal(t0.Add(2*time.Minute)) {
		t.Fatalf("latest %+v, want 45 observed at +2m", l)
	}
	save(60, reset.Add(-5*time.Hour), t0.Add(3*time.Minute)) // an earlier window
	if l := latest(); l.UsedPercent != 45 {
		t.Fatalf("kept %v%%, want 45 (an earlier window's reading)", l.UsedPercent)
	}
	save(2, reset.Add(5*time.Hour), t0.Add(4*time.Hour)) // the next window
	if l := latest(); l.UsedPercent != 2 || !l.ResetsAt.Equal(reset.Add(5*time.Hour)) {
		t.Fatalf("latest %+v, want the next window at 2%%", l)
	}
}

// Save reports a move when a window is new or its percentage or reset time changed, not when
// only a newer observation of the same numbers was written, nor when nothing was kept.
func TestLimitRepoSaveReportsMovedNumbers(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	repo := NewLimitRepo(db)
	t0 := time.Date(2026, 12, 21, 6, 0, 0, 0, time.UTC)
	reset := t0.Add(3 * time.Hour)
	for _, step := range []struct {
		name  string
		used  float64
		reset time.Time
		seen  time.Time
		moved bool
	}{
		{"first reading", 7, reset, t0, true},
		{"same numbers, later", 7, reset, t0.Add(time.Minute), false},
		{"higher percentage", 9, reset, t0.Add(2 * time.Minute), true},
		{"lower percentage, same window", 3, reset, t0.Add(3 * time.Minute), false},
		{"older observation", 50, reset, t0, false},
		{"next window", 1, reset.Add(5 * time.Hour), t0.Add(4 * time.Hour), true},
	} {
		moved, err := repo.Save(ctx, "claude", []domain.PlanLimit{{Window: "five_hour", UsedPercent: step.used, WindowMinutes: 300, ResetsAt: step.reset, ObservedAt: step.seen}})
		if err != nil || moved != step.moved {
			t.Fatalf("%s: moved %v, %v; want %v", step.name, moved, err, step.moved)
		}
	}
}
