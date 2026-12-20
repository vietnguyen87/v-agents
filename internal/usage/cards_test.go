package usage

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

func TestParsePeriod(t *testing.T) {
	for in, want := range map[string]Period{"": PeriodToday, "today": PeriodToday, "7d": Period7Days, "all": PeriodAll} {
		if got, ok := ParsePeriod(in); !ok || got != want {
			t.Errorf("ParsePeriod(%q) = %q %v, want %q", in, got, ok, want)
		}
	}
	for _, in := range []string{"week", "1d", "TODAY", " all"} {
		if _, ok := ParsePeriod(in); ok {
			t.Errorf("ParsePeriod(%q) accepted", in)
		}
	}
}

// "today" starts at midnight in the host's zone (the zone of now), "7d" seven 24-hour days
// back, "all" has no start.
func TestCardsPeriodStart(t *testing.T) {
	saigon, err := time.LoadLocation("Asia/Saigon")
	if err != nil {
		t.Skip("no zone database:", err)
	}
	now := time.Date(2026, 12, 20, 0, 30, 0, 0, saigon)
	for _, c := range []struct {
		p    Period
		want time.Time
	}{
		{PeriodToday, time.Date(2026, 12, 19, 17, 0, 0, 0, time.UTC)},
		{Period7Days, now.Add(-7 * 24 * time.Hour)},
		{PeriodAll, time.Time{}},
	} {
		repo := &memRepo{}
		got, err := NewTracker(repo, nil, fixed).Cards(context.Background(), c.p, now, nil)
		if err != nil {
			t.Fatal(err)
		}
		if !repo.since.Equal(c.want) {
			t.Errorf("%s: rows asked since %v, want %v", c.p, repo.since, c.want)
		}
		if c.want.IsZero() != (got.Since == nil) || (got.Since != nil && (!got.Since.Equal(c.want) || got.Since.Location() != time.UTC)) {
			t.Errorf("%s: since = %v, want %v in UTC", c.p, got.Since, c.want)
		}
		if got.Period != c.p || got.Agents == nil {
			t.Errorf("%s: period %q agents %v", c.p, got.Period, got.Agents)
		}
	}
}

// One card per installed agent in the given order; an agent with no rows has zero totals;
// rows of an agent that is not installed are not shown. by_model groups by the stored
// model ("" → "unknown") ordered by output; top_tasks holds the three largest tasks.
func TestCardsBuildsOneCardPerAgent(t *testing.T) {
	now := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	repo := &memRepo{
		rows: []domain.AgentUsage{
			{TaskID: "a", Provider: "claude", SessionID: "s1", Model: "claude-opus-5-5", InputTokens: 1000, OutputTokens: 20, CacheReadTokens: 900000, CacheCreationTokens: 30000},
			{TaskID: "a", Provider: "claude", SessionID: "s1", Model: "claude-sonnet-5-5", InputTokens: 200, OutputTokens: 10},
			{TaskID: "b", Provider: "claude", SessionID: "s2", OutputTokens: 5},
			{TaskID: "c", Provider: "claude", SessionID: "s3", Model: "claude-opus-5-5", OutputTokens: 40},
			{TaskID: "d", Provider: "claude", SessionID: "s4", Model: "claude-opus-5-5", OutputTokens: 1},
			{TaskID: "e", Provider: "gemini", SessionID: "s5", OutputTokens: 99},
		},
		titles: map[string]string{"a": "Task A", "b": "Task B"},
		active: map[string]int{"claude": 2, "gemini": 1},
	}
	lim := &memLimits{saved: map[string][]domain.PlanLimit{"codex": {
		{Window: "primary", UsedPercent: 12, WindowMinutes: 300, ResetsAt: now.Add(2 * time.Hour), ObservedAt: now.Add(-time.Minute)},
		{Window: "secondary", UsedPercent: 2, WindowMinutes: 10080, ResetsAt: now.Add(-time.Hour), ObservedAt: now.Add(-48 * time.Hour)},
	}}}
	got, err := NewTracker(repo, lim, fixed).Cards(context.Background(), PeriodAll, now,
		[]AgentInfo{{Provider: "claude", Version: "2.1.334"}, {Provider: "codex", Version: "0.177.3"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Agents) != 2 || got.Agents[0].Provider != "claude" || got.Agents[1].Provider != "codex" {
		t.Fatalf("agents = %+v, want claude then codex only", got.Agents)
	}
	c := got.Agents[0]
	if c.Version != "2.1.334" || c.RunningTasks != 2 || len(c.Limits) != 0 || c.Limits == nil {
		t.Errorf("claude header = %+v", c)
	}
	tot := c.Totals
	if tot.Tasks != 4 || tot.InputTokens != 1200 || tot.OutputTokens != 76 || tot.CacheReadTokens != 900000 || tot.CacheCreationTokens != 30000 {
		t.Errorf("claude totals = %+v", tot)
	}
	if tot.CacheHitPercent == nil || *tot.CacheHitPercent != 96.6 {
		t.Errorf("cache hit = %v, want 96.6 (900000 of 931200 input)", tot.CacheHitPercent)
	}
	wantModels := []ModelShare{{"claude-opus-5-5", 61, 3}, {"claude-sonnet-5-5", 10, 1}, {"unknown", 5, 1}}
	if len(c.ByModel) != 3 || c.ByModel[0] != wantModels[0] || c.ByModel[1] != wantModels[1] || c.ByModel[2] != wantModels[2] {
		t.Errorf("by model = %+v\nwant       %+v", c.ByModel, wantModels)
	}
	wantTop := []TopTask{{"c", "", 40}, {"a", "Task A", 30}, {"b", "Task B", 5}}
	if len(c.TopTasks) != 3 || c.TopTasks[0] != wantTop[0] || c.TopTasks[1] != wantTop[1] || c.TopTasks[2] != wantTop[2] {
		t.Errorf("top tasks = %+v\nwant        %+v", c.TopTasks, wantTop)
	}

	x := got.Agents[1]
	if x.Totals.Tasks != 0 || x.Totals.CacheHitPercent != nil || x.Totals.ReportedCostUSD != nil || x.RunningTasks != 0 {
		t.Errorf("codex totals = %+v, want zero with no cache hit figure", x.Totals)
	}
	if x.ByModel == nil || x.TopTasks == nil || len(x.ByModel)+len(x.TopTasks) != 0 {
		t.Errorf("codex lists = %v %v, want empty (encoded as [])", x.ByModel, x.TopTasks)
	}
	if len(x.Limits) != 2 || x.Limits[0].Window != "primary" || x.Limits[0].Stale || !x.Limits[1].Stale || x.Limits[1].UsedPercent != 2 {
		t.Errorf("codex limits = %+v, want primary fresh and secondary stale (its reset has passed)", x.Limits)
	}

	raw, _ := json.Marshal(got)
	for _, k := range []string{`"period":"all"`, `"agents":[`, `"running_tasks":2`, `"cache_hit_percent":96.6`, `"by_model":[`, `"top_tasks":[`,
		`"cost_complete":false`, `"reported_cost_usd":null`, `"window_minutes":300`, `"stale":true`, `"resets_at":"`, `"observed_at":"`, `"task_id":"c"`} {
		if !strings.Contains(string(raw), k) {
			t.Errorf("JSON lacks %s: %s", k, raw)
		}
	}
	if strings.Contains(string(raw), `"since"`) {
		t.Errorf("period all must have no since: %s", raw)
	}
}
