package sqlite

import (
	"context"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/resource"
)

var _ resource.MetricRepository = (*MetricRepo)(nil)

func TestMetricRepoRecentAndDelete(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	r := NewMetricRepo(db)
	base := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	for i := 0; i < 4; i++ {
		m := domain.HostMetric{CPUPercent: float64(i), Load1: 0.5, ActiveSessions: i, CreatedAt: base.Add(time.Duration(i) * time.Minute)}
		if err := r.Insert(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	got, err := r.Recent(ctx, base.Add(time.Minute), 2)
	if err != nil || len(got) != 2 || got[0].CPUPercent != 3 || got[1].CPUPercent != 2 || got[0].Load1 != 0.5 {
		t.Fatalf("Recent = %+v, %v; want the newest two, newest first", got, err)
	}
	if err := r.DeleteBefore(ctx, base.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if left, _ := r.Recent(ctx, time.Time{}, 10); len(left) != 2 || left[1].CPUPercent != 2 {
		t.Fatalf("after delete: %+v, want samples 2 and 3", left)
	}
}
