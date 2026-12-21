package usage

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

// memRepo is an in-memory Repository that replaces a session's rows like the table does.
type memRepo struct {
	rows     []domain.AgentUsage
	since    time.Time
	err      error
	pending  []PendingModel
	titles   map[string]string
	active   map[string]int
	replaces int
}

func (m *memRepo) ReplaceSession(_ context.Context, taskID, sessionID string, rows []domain.AgentUsage) error {
	if m.err != nil {
		return m.err
	}
	m.replaces++
	var created time.Time
	kept := m.rows[:0:0]
	for _, r := range m.rows {
		if r.TaskID == taskID && r.SessionID == sessionID {
			if created.IsZero() {
				created = r.CreatedAt
			}
			continue
		}
		kept = append(kept, r)
	}
	for _, r := range rows {
		if !created.IsZero() {
			r.CreatedAt = created
		}
		r.ID = int64(len(kept) + 1)
		kept = append(kept, r)
	}
	m.rows = kept
	return nil
}

func (m *memRepo) UpdatedSince(_ context.Context, since time.Time) ([]domain.AgentUsage, error) {
	m.since = since // filtering on updated_at is the table's job, tested in storage/sqlite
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

func (m *memRepo) WithoutModel(context.Context) ([]PendingModel, error) { return m.pending, m.err }

func (m *memRepo) TaskTitles(_ context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	for _, id := range ids {
		if v, ok := m.titles[id]; ok {
			out[id] = v
		}
	}
	return out, m.err
}

func (m *memRepo) ActiveTasks(context.Context) (map[string]int, error) { return m.active, m.err }

// memLimits is a LimitStore that records what it was given.
type memLimits struct {
	saved map[string][]domain.PlanLimit
	err   error
}

// Save replaces the provider's windows; moved when the numbers differ from the stored ones.
func (m *memLimits) Save(_ context.Context, provider string, l []domain.PlanLimit) (bool, error) {
	if m.err != nil {
		return false, m.err
	}
	if m.saved == nil {
		m.saved = map[string][]domain.PlanLimit{}
	}
	numbers := func(ls []domain.PlanLimit) string {
		out := ""
		for _, x := range ls {
			out += fmt.Sprintf("%s %g %d;", x.Window, x.UsedPercent, x.ResetsAt.Unix())
		}
		return out
	}
	moved := numbers(m.saved[provider]) != numbers(l)
	m.saved[provider] = l
	return moved, nil
}

func (m *memLimits) Latest(context.Context) (map[string][]domain.PlanLimit, error) {
	return m.saved, m.err
}

var at = time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)

func cost(v float64) *float64 { return &v }

func fixed() time.Time { return at }

func TestRecordStoresTheReportedNumbers(t *testing.T) {
	ctx := context.Background()
	repo := &memRepo{}
	tr := NewTracker(repo, nil, fixed)
	if err := tr.Record(ctx, "t1", "claude", "s1", nil); err != nil || len(repo.rows) != 0 {
		t.Fatalf("nil usage must store nothing: %v %+v", err, repo.rows)
	}
	u := &agent.Usage{InputTokens: 10, OutputTokens: 5, CacheReadTokens: 3, CacheCreationTokens: 2, CostUSD: cost(0.5), Source: "transcript"}
	if err := tr.Record(ctx, "t1", "claude", "s1", u); err != nil {
		t.Fatal(err)
	}
	want := domain.AgentUsage{ID: 1, TaskID: "t1", Provider: "claude", SessionID: "s1", InputTokens: 10, OutputTokens: 5,
		CacheReadTokens: 3, CacheCreationTokens: 2, CostUSD: u.CostUSD, Source: "transcript", CreatedAt: at, UpdatedAt: at}
	if len(repo.rows) != 1 || repo.rows[0] != want {
		t.Fatalf("stored %+v\nwant   %+v", repo.rows, want)
	}
	repo.err = errors.New("db down")
	if err := tr.Record(ctx, "t1", "claude", "s1", u); err == nil {
		t.Fatal("a storage error must be returned")
	}
}

// A session split by model gets one row per model; a later reading replaces all of them.
// A session with a reported cost keeps one row without a model, since the cost covers
// every model and cannot be split.
func TestRecordOneRowPerModel(t *testing.T) {
	ctx := context.Background()
	repo := &memRepo{}
	tr := NewTracker(repo, nil, fixed)
	u := &agent.Usage{InputTokens: 4, OutputTokens: 30, Source: "claude transcript", SourceFile: "a.jsonl", ByModel: []agent.ModelUsage{
		{Model: "opus", InputTokens: 3, OutputTokens: 20}, {Model: "sonnet", InputTokens: 1, OutputTokens: 10}}}
	if err := tr.Record(ctx, "t1", "claude", "s1", u); err != nil {
		t.Fatal(err)
	}
	if len(repo.rows) != 2 || repo.rows[0].Model != "opus" || repo.rows[0].OutputTokens != 20 || repo.rows[1].Model != "sonnet" ||
		repo.rows[1].InputTokens != 1 || repo.rows[1].Source != "claude transcript" || repo.rows[1].Provider != "claude" ||
		repo.rows[0].SourceFile != "a.jsonl" || repo.rows[1].SourceFile != "a.jsonl" {
		t.Fatalf("rows = %+v, want one per model", repo.rows)
	}
	u = &agent.Usage{OutputTokens: 50, ByModel: []agent.ModelUsage{{Model: "opus", OutputTokens: 50}}}
	if err := tr.Record(ctx, "t1", "claude", "s1", u); err != nil {
		t.Fatal(err)
	}
	if len(repo.rows) != 1 || repo.rows[0].Model != "opus" || repo.rows[0].OutputTokens != 50 {
		t.Fatalf("rows = %+v, want the newer reading only", repo.rows)
	}
	u = &agent.Usage{OutputTokens: 9, CostUSD: cost(1), ByModel: []agent.ModelUsage{{Model: "a", OutputTokens: 4}, {Model: "b", OutputTokens: 5}}}
	if err := tr.Record(ctx, "t2", "claude", "s2", u); err != nil {
		t.Fatal(err)
	}
	r := repo.rows[1]
	if len(repo.rows) != 2 || r.Model != "" || r.OutputTokens != 9 || r.CostUSD == nil || *r.CostUSD != 1 {
		t.Fatalf("costed session = %+v, want one row without a model", repo.rows)
	}
}

// Limits go to the limit store under the provider; usage without limits saves none; a
// failing limit store fails the record.
func TestRecordSavesLimits(t *testing.T) {
	ctx := context.Background()
	lim := &memLimits{}
	tr := NewTracker(&memRepo{}, lim, fixed)
	if err := tr.Record(ctx, "t1", "codex", "s1", &agent.Usage{OutputTokens: 1}); err != nil || lim.saved != nil {
		t.Fatalf("no limits saved %v, %v", lim.saved, err)
	}
	reset := at.Add(2 * time.Hour)
	u := &agent.Usage{OutputTokens: 1, Limits: []agent.Limit{{Window: "primary", UsedPercent: 12, WindowMinutes: 300, ResetsAt: reset, ObservedAt: at}}}
	if err := tr.Record(ctx, "t1", "codex", "s1", u); err != nil {
		t.Fatal(err)
	}
	want := []domain.PlanLimit{{Window: "primary", UsedPercent: 12, WindowMinutes: 300, ResetsAt: reset, ObservedAt: at}}
	if !slices.Equal(lim.saved["codex"], want) {
		t.Fatalf("saved %+v, want %+v", lim.saved, want)
	}
	lim.err = errors.New("db down")
	if err := tr.Record(ctx, "t1", "codex", "s1", u); err == nil {
		t.Fatal("a limit store error must be returned")
	}
}

// fakeProvider reads usage from a fixed map of transcript paths.
type fakeProvider struct {
	agent.Provider
	transcripts map[string]string // provider session id → path
	usage       map[string]*agent.Usage
}

func (f fakeProvider) TranscriptFor(id string) (string, bool) {
	p, ok := f.transcripts[id]
	return p, ok
}

func (f fakeProvider) Usage(src agent.UsageSource) (*agent.Usage, error) {
	return f.usage[src.TranscriptPath], nil
}

// Backfill splits an old row by model only when the transcript's totals equal the stored
// numbers, keeping its times, so no figure and no period changes. Rows whose transcript is
// gone, differs, names no model or whose provider cannot find transcripts stay as they are.
func TestBackfillModels(t *testing.T) {
	old := at.Add(-72 * time.Hour)
	row := func(task, sess, provider string, out int64) domain.AgentUsage {
		return domain.AgentUsage{TaskID: task, SessionID: sess, Provider: provider, InputTokens: 4, OutputTokens: out,
			Source: "claude transcript", CreatedAt: old, UpdatedAt: old.Add(time.Minute)}
	}
	repo := &memRepo{}
	for _, r := range []domain.AgentUsage{row("a", "s1", "claude", 30), row("b", "s2", "claude", 7), row("c", "s3", "claude", 5),
		row("d", "s4", "claude", 5), row("e", "s5", "codex", 5)} {
		repo.rows = append(repo.rows, r)
	}
	repo.pending = []PendingModel{{repo.rows[0], "p1"}, {repo.rows[1], "p2"}, {repo.rows[2], "gone"}, {repo.rows[3], "p4"}, {repo.rows[4], "p5"}}
	split := &agent.Usage{InputTokens: 4, OutputTokens: 30, ByModel: []agent.ModelUsage{
		{Model: "opus", InputTokens: 3, OutputTokens: 20}, {Model: "sonnet", InputTokens: 1, OutputTokens: 10}}}
	claude := fakeProvider{transcripts: map[string]string{"p1": "/t1", "p2": "/t2", "p4": "/t4"}, usage: map[string]*agent.Usage{
		"/t1": split,
		"/t2": {InputTokens: 4, OutputTokens: 9, ByModel: []agent.ModelUsage{{Model: "opus", InputTokens: 4, OutputTokens: 9}}}, // grew since
		"/t4": {InputTokens: 4, OutputTokens: 5, ByModel: []agent.ModelUsage{{InputTokens: 4, OutputTokens: 5}}},                // no model named
	}}
	get := func(id string) (agent.Provider, error) {
		if id == "claude" {
			return claude, nil
		}
		return nil, fmt.Errorf("unknown %q", id) // codex: no transcript lookup here
	}
	n, err := NewTracker(repo, nil, fixed).BackfillModels(context.Background(), get)
	if err != nil || n != 1 {
		t.Fatalf("BackfillModels = %d, %v; want 1 row split", n, err)
	}
	a, _ := repo.ForTask(context.Background(), "a")
	if len(a) != 2 || a[0].Model != "opus" || a[0].OutputTokens != 20 || a[1].Model != "sonnet" ||
		!a[0].UpdatedAt.Equal(old.Add(time.Minute)) || !a[0].CreatedAt.Equal(old) || a[0].Source != "claude transcript" {
		t.Fatalf("task a = %+v, want split by model with its old times", a)
	}
	for _, id := range []string{"b", "c", "d", "e"} {
		if rs, _ := repo.ForTask(context.Background(), id); len(rs) != 1 || rs[0].Model != "" {
			t.Errorf("task %s = %+v, want unchanged", id, rs)
		}
	}
	if repo.replaces != 1 {
		t.Errorf("%d writes, want 1", repo.replaces)
	}
}

// Totals are per provider in name order; a task counts once however many
// sessions it has; cost is summed only over sessions that reported one.
func TestSummaryTotals(t *testing.T) {
	repo := &memRepo{rows: []domain.AgentUsage{
		{TaskID: "a", Provider: "claude", SessionID: "1", InputTokens: 100, OutputTokens: 10, CacheReadTokens: 7, CacheCreationTokens: 1, CostUSD: cost(0.25)},
		{TaskID: "b", Provider: "codex", SessionID: "1", InputTokens: 50, OutputTokens: 5},
		{TaskID: "a", Provider: "claude", SessionID: "2", InputTokens: 1, OutputTokens: 2, CacheReadTokens: 3, CacheCreationTokens: 4, CostUSD: cost(0.5)},
		{TaskID: "c", Provider: "claude", SessionID: "1", InputTokens: 9},
	}}
	since := at.Add(-time.Hour)
	got, err := NewTracker(repo, nil, fixed).Summary(context.Background(), since)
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

// Providers come in name order, whatever order their rows were written in: a session's rows
// are rewritten on every reading, so row order would move a provider each time.
func TestSummaryOrdersProvidersByName(t *testing.T) {
	repo := &memRepo{rows: []domain.AgentUsage{{TaskID: "b", Provider: "codex"}, {TaskID: "a", Provider: "claude"}}}
	got, _ := NewTracker(repo, nil, fixed).Summary(context.Background(), time.Time{})
	if len(got) != 2 || got[0].Provider != "claude" || got[1].Provider != "codex" {
		t.Fatalf("providers = %+v, want claude then codex", got)
	}
}

// Model rows of one session add up to the session: a task split over two models counts once.
func TestSummaryCountsATaskOnceAcrossModels(t *testing.T) {
	repo := &memRepo{rows: []domain.AgentUsage{
		{TaskID: "a", Provider: "claude", SessionID: "1", Model: "opus", OutputTokens: 20},
		{TaskID: "a", Provider: "claude", SessionID: "1", Model: "sonnet", OutputTokens: 10},
	}}
	got, _ := NewTracker(repo, nil, fixed).Summary(context.Background(), time.Time{})
	if len(got) != 1 || got[0].Tasks != 1 || got[0].OutputTokens != 30 {
		t.Fatalf("totals = %+v, want 1 task and 30 output tokens", got)
	}
}

func TestSummaryCompleteCostAndEmpty(t *testing.T) {
	tr := NewTracker(&memRepo{rows: []domain.AgentUsage{{TaskID: "a", Provider: "claude", CostUSD: cost(1)}}}, nil, nil)
	got, _ := tr.Summary(context.Background(), time.Time{})
	if len(got) != 1 || !got[0].CostComplete || *got[0].ReportedCostUSD != 1 {
		t.Fatalf("complete cost: %+v", got)
	}
	empty, err := NewTracker(&memRepo{}, nil, nil).Summary(context.Background(), time.Time{})
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("no rows must give an empty, non-nil list (encoded as []): %#v %v", empty, err)
	}
	if _, err := NewTracker(&memRepo{err: errors.New("x")}, nil, nil).Summary(context.Background(), time.Time{}); err == nil {
		t.Fatal("a storage error must be returned")
	}
}

func TestForTask(t *testing.T) {
	repo := &memRepo{rows: []domain.AgentUsage{{TaskID: "a"}, {TaskID: "b"}, {TaskID: "a"}}}
	got, err := NewTracker(repo, nil, nil).ForTask(context.Background(), "a")
	if err != nil || len(got) != 2 {
		t.Fatalf("ForTask(a) = %+v, %v", got, err)
	}
}

// countingLimits is a LimitStore that counts its writes.
type countingLimits struct {
	memLimits
	saves int
}

func (c *countingLimits) Save(ctx context.Context, provider string, l []domain.PlanLimit) (bool, error) {
	c.saves++
	return c.memLimits.Save(ctx, provider, l)
}

// Limits reported on their own (Claude's status line refreshes every few seconds) are written
// when the numbers change or the last write of the same numbers is a minute old.
func TestRecordLimitsSkipsAnUnchangedReadingWithinAMinute(t *testing.T) {
	ctx := context.Background()
	now := at
	lim := &countingLimits{}
	tr := NewTracker(&memRepo{}, lim, func() time.Time { return now })
	reading := func(used float64) []agent.Limit {
		return []agent.Limit{{Window: "five_hour", UsedPercent: used, WindowMinutes: 300, ResetsAt: at.Add(time.Hour), ObservedAt: now}}
	}
	for _, step := range []struct {
		after time.Duration
		used  float64
		saves int
	}{
		{0, 9, 1}, {30 * time.Second, 9, 1}, {59 * time.Second, 9, 1}, {61 * time.Second, 9, 2}, {62 * time.Second, 10, 3},
	} {
		now = at.Add(step.after)
		if err := tr.RecordLimits(ctx, "claude", reading(step.used)); err != nil {
			t.Fatal(err)
		}
		if lim.saves != step.saves {
			t.Fatalf("after %v: %d writes, want %d", step.after, lim.saves, step.saves)
		}
	}
	if got := lim.saved["claude"]; len(got) != 1 || got[0].UsedPercent != 10 || !got[0].ObservedAt.Equal(at.Add(62*time.Second)) {
		t.Fatalf("stored %+v", got)
	}
	if err := tr.RecordLimits(ctx, "claude", nil); err != nil || lim.saves != 3 {
		t.Fatalf("an empty reading wrote: %d, %v", lim.saves, err)
	}
}

// limitReader is a provider that keeps plan limits on disk.
type limitReader struct {
	agent.Provider
	id     string
	limits []agent.Limit
	err    error
}

func (l limitReader) ID() string                          { return l.id }
func (l limitReader) LocalLimits() ([]agent.Limit, error) { return l.limits, l.err }

// Each reader's limits are kept under its provider; a provider that is no reader is
// skipped, and one reader's error neither stops the others nor goes unreported.
func TestRecordLocalLimits(t *testing.T) {
	ctx := context.Background()
	lim := &memLimits{}
	tr := NewTracker(&memRepo{}, lim, fixed)
	reading := []agent.Limit{{Window: "five_hour", UsedPercent: 2, WindowMinutes: 300, ResetsAt: at.Add(time.Hour), ObservedAt: at}}
	err := tr.RecordLocalLimits(ctx, []agent.Provider{
		limitReader{id: "broken", err: errors.New("permission denied")},
		fakeProvider{},
		limitReader{id: "claude", limits: reading},
	})
	if err == nil || !strings.Contains(err.Error(), "broken: permission denied") {
		t.Fatalf("err = %v; want the broken reader's error", err)
	}
	want := []domain.PlanLimit{domain.PlanLimit(reading[0])}
	if !slices.Equal(lim.saved["claude"], want) || len(lim.saved) != 1 {
		t.Fatalf("saved %+v, want claude's reading only", lim.saved)
	}
}

// OnLimitsChanged runs after a reading with new numbers is stored, once per change: not for
// a skipped or re-observed reading, nor for limits that came with task usage (whose caller
// announces the usage itself).
func TestRecordLimitsAnnouncesNewNumbers(t *testing.T) {
	ctx := context.Background()
	now := at
	tr := NewTracker(&memRepo{}, &memLimits{}, func() time.Time { return now })
	var told []string
	tr.OnLimitsChanged(func(_ context.Context, provider string) { told = append(told, provider) })
	reading := func(used float64) []agent.Limit {
		return []agent.Limit{{Window: "five_hour", UsedPercent: used, WindowMinutes: 300, ResetsAt: at.Add(time.Hour), ObservedAt: now}}
	}
	for _, step := range []struct {
		after time.Duration
		used  float64
		told  int
	}{{0, 9, 1}, {10 * time.Second, 9, 1}, {2 * time.Minute, 9, 1}, {3 * time.Minute, 12, 2}} {
		now = at.Add(step.after)
		if err := tr.RecordLimits(ctx, "claude", reading(step.used)); err != nil {
			t.Fatal(err)
		}
		if len(told) != step.told {
			t.Fatalf("after %v: told %v, want %d", step.after, told, step.told)
		}
	}
	if err := tr.Record(ctx, "t1", "claude", "s1", &agent.Usage{OutputTokens: 1, Limits: reading(30)}); err != nil {
		t.Fatal(err)
	}
	if len(told) != 2 {
		t.Fatalf("task usage announced its limits: %v", told)
	}
}

// limitFetcher is a provider whose CLI is asked for the account's limits.
type limitFetcher struct {
	agent.Provider
	id     string
	limits []agent.Limit
	err    error
}

func (l limitFetcher) ID() string { return l.id }
func (l limitFetcher) FetchLimits(context.Context) ([]agent.Limit, error) {
	return l.limits, l.err
}

// Each fetcher's limits are kept under its provider; a reader that is no fetcher is skipped,
// and one fetcher's error neither stops the others nor goes unreported.
func TestRecordFetchedLimits(t *testing.T) {
	ctx := context.Background()
	lim := &memLimits{}
	tr := NewTracker(&memRepo{}, lim, fixed)
	reading := []agent.Limit{{Window: "primary", UsedPercent: 0, WindowMinutes: 300, ResetsAt: at.Add(5 * time.Hour), ObservedAt: at}}
	err := tr.RecordFetchedLimits(ctx, []agent.Provider{
		limitFetcher{id: "claude", err: errors.New("claude /usage: exit status 1")},
		limitReader{id: "reader", limits: reading},
		limitFetcher{id: "codex", limits: reading},
	})
	if err == nil || !strings.Contains(err.Error(), "claude: claude /usage") {
		t.Fatalf("err = %v; want claude's error", err)
	}
	want := []domain.PlanLimit{domain.PlanLimit(reading[0])}
	if !slices.Equal(lim.saved["codex"], want) || len(lim.saved) != 1 {
		t.Fatalf("saved %+v, want codex's reading only", lim.saved)
	}
}
