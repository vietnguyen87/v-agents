package sqlite

import (
	"context"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/usage"
)

var _ usage.Repository = (*UsageRepo)(nil)

// A session's newer numbers replace its row (they are cumulative), keeping created_at;
// another session of the same task gets its own row.
func TestUsageRepoUpsertLatest(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)
	tr := usage.NewTracker(NewUsageRepo(db), func() time.Time { return now })
	c := 0.5
	if err := tr.Record(ctx, "t1", "claude", "s1", &agent.Usage{InputTokens: 10, Source: "hook"}); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := tr.Record(ctx, "t1", "claude", "s1", &agent.Usage{InputTokens: 30, OutputTokens: 4, CostUSD: &c, Source: "transcript"}); err != nil {
		t.Fatal(err)
	}
	if err := tr.Record(ctx, "t1", "claude", "s2", &agent.Usage{InputTokens: 1, Source: "hook"}); err != nil {
		t.Fatal(err)
	}
	rows, err := tr.ForTask(ctx, "t1")
	if err != nil || len(rows) != 2 {
		t.Fatalf("ForTask = %+v, %v; want 2 rows", rows, err)
	}
	r := rows[0]
	if r.InputTokens != 30 || r.OutputTokens != 4 || r.CostUSD == nil || *r.CostUSD != 0.5 || r.Source != "transcript" {
		t.Errorf("replaced row = %+v", r)
	}
	if !r.CreatedAt.Equal(now.Add(-time.Minute)) || !r.UpdatedAt.Equal(now) {
		t.Errorf("created %v updated %v: created_at must stay, updated_at must move", r.CreatedAt, r.UpdatedAt)
	}
}

// UpdatedSince filters on updated_at; the zero time returns every row.
func TestUsageRepoUpdatedSince(t *testing.T) {
	db, _ := openTx(t)
	ctx := context.Background()
	repo := NewUsageRepo(db)
	old := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	recent := old.Add(48 * time.Hour)
	for i, at := range []time.Time{old, recent} {
		u := domain.AgentUsage{TaskID: string(rune('a' + i)), Provider: "claude", Source: "hook", CreatedAt: at, UpdatedAt: at}
		if err := repo.Upsert(ctx, u); err != nil {
			t.Fatal(err)
		}
	}
	if all, _ := repo.UpdatedSince(ctx, time.Time{}); len(all) != 2 || all[0].TaskID != "a" {
		t.Fatalf("all rows = %+v", all)
	}
	if got, _ := repo.UpdatedSince(ctx, old.Add(time.Hour)); len(got) != 1 || got[0].TaskID != "b" {
		t.Fatalf("rows since = %+v, want only b", got)
	}
}
