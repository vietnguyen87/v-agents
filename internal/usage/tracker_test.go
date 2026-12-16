package usage

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

// memRepo is an in-memory Repository with the same upsert key as the table.
type memRepo struct {
	rows  []domain.AgentUsage
	since time.Time
	err   error
}

func (m *memRepo) Upsert(_ context.Context, u domain.AgentUsage) error {
	if m.err != nil {
		return m.err
	}
	for i, r := range m.rows {
		if r.TaskID == u.TaskID && r.SessionID == u.SessionID {
			u.ID, u.CreatedAt = r.ID, r.CreatedAt
			m.rows[i] = u
			return nil
		}
	}
	u.ID = int64(len(m.rows) + 1)
	m.rows = append(m.rows, u)
	return nil
}

func (m *memRepo) UpdatedSince(_ context.Context, since time.Time) ([]domain.AgentUsage, error) {
	m.since = since
	return m.rows, m.err
}

func (m *memRepo) ForTask(_ context.Context, taskID string) ([]domain.AgentUsage, error) {
	var out []domain.AgentUsage
	for _, r := range m.rows {
		if r.TaskID == taskID {
			out = append(out, r)
		}
	}
	return out, m.err
}

var at = time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)

func cost(v float64) *float64 { return &v }

func TestRecordStoresTheReportedNumbers(t *testing.T) {
	ctx := context.Background()
	repo := &memRepo{}
	tr := NewTracker(repo, func() time.Time { return at })
	if err := tr.Record(ctx, "t1", "claude", "s1", nil); err != nil || len(repo.rows) != 0 {
		t.Fatalf("nil usage must store nothing: %v %+v", err, repo.rows)
	}
	u := &agent.Usage{InputTokens: 10, OutputTokens: 5, CacheReadTokens: 3, CacheCreationTokens: 2, CostUSD: cost(0.5), Source: "transcript"}
	if err := tr.Record(ctx, "t1", "claude", "s1", u); err != nil {
		t.Fatal(err)
	}
	want := domain.AgentUsage{ID: 1, TaskID: "t1", Provider: "claude", SessionID: "s1", InputTokens: 10, OutputTokens: 5,
		CacheReadTokens: 3, CacheCreationTokens: 2, CostUSD: u.CostUSD, Source: "transcript", CreatedAt: at, UpdatedAt: at}
	if got := repo.rows[0]; got != want {
		t.Fatalf("stored %+v\nwant   %+v", got, want)
	}
	repo.err = errors.New("db down")
	if err := tr.Record(ctx, "t1", "claude", "s1", u); err == nil {
		t.Fatal("a storage error must be returned")
	}
}

// Totals are per provider in order of first appearance; a task counts once however many
// sessions it has; cost is summed only over sessions that reported one.
func TestSummaryTotals(t *testing.T) {
	repo := &memRepo{rows: []domain.AgentUsage{
		{TaskID: "a", Provider: "claude", SessionID: "1", InputTokens: 100, OutputTokens: 10, CacheReadTokens: 7, CacheCreationTokens: 1, CostUSD: cost(0.25)},
		{TaskID: "b", Provider: "codex", SessionID: "1", InputTokens: 50, OutputTokens: 5},
		{TaskID: "a", Provider: "claude", SessionID: "2", InputTokens: 1, OutputTokens: 2, CacheReadTokens: 3, CacheCreationTokens: 4, CostUSD: cost(0.5)},
		{TaskID: "c", Provider: "claude", SessionID: "1", InputTokens: 9},
	}}
	since := at.Add(-time.Hour)
	got, err := NewTracker(repo, func() time.Time { return at }).Summary(context.Background(), since)
	if err != nil {
		t.Fatal(err)
	}
	if !repo.since.Equal(since) {
		t.Errorf("since passed to the repository = %v, want %v", repo.since, since)
	}
	if len(got) != 2 || got[0].Provider != "claude" || got[1].Provider != "codex" {
		t.Fatalf("providers = %+v, want claude then codex", got)
	}
	c := got[0]
	if c.Tasks != 2 || c.InputTokens != 110 || c.OutputTokens != 12 || c.CacheReadTokens != 10 || c.CacheCreationTokens != 5 {
		t.Errorf("claude totals = %+v", c)
	}
	if c.ReportedCostUSD == nil || *c.ReportedCostUSD != 0.75 || c.CostComplete {
		t.Errorf("claude cost = %v complete=%v, want 0.75 and incomplete (task c reported none)", c.ReportedCostUSD, c.CostComplete)
	}
	x := got[1]
	if x.Tasks != 1 || x.InputTokens != 50 || x.ReportedCostUSD != nil || x.CostComplete {
		t.Errorf("codex totals = %+v, want no cost and incomplete", x)
	}
}

func TestSummaryCompleteCostAndEmpty(t *testing.T) {
	tr := NewTracker(&memRepo{rows: []domain.AgentUsage{{TaskID: "a", Provider: "claude", CostUSD: cost(1)}}}, nil)
	got, _ := tr.Summary(context.Background(), time.Time{})
	if len(got) != 1 || !got[0].CostComplete || *got[0].ReportedCostUSD != 1 {
		t.Fatalf("complete cost: %+v", got)
	}
	empty, err := NewTracker(&memRepo{}, nil).Summary(context.Background(), time.Time{})
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("no rows must give an empty, non-nil list (encoded as []): %#v %v", empty, err)
	}
	if _, err := NewTracker(&memRepo{err: errors.New("x")}, nil).Summary(context.Background(), time.Time{}); err == nil {
		t.Fatal("a storage error must be returned")
	}
}

func TestForTask(t *testing.T) {
	repo := &memRepo{rows: []domain.AgentUsage{{TaskID: "a"}, {TaskID: "b"}, {TaskID: "a"}}}
	got, err := NewTracker(repo, nil).ForTask(context.Background(), "a")
	if err != nil || len(got) != 2 {
		t.Fatalf("ForTask(a) = %+v, %v", got, err)
	}
}
