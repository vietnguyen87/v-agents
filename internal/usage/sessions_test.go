package usage

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

// sessionScanner is a provider keeping session files on disk; reads counts SessionDays calls.
type sessionScanner struct {
	agent.Provider
	id    string
	files []agent.SessionFile
	days  map[string][]agent.DayUsage
	bad   map[string]bool
	reads map[string]int
}

func (s *sessionScanner) ID() string                                { return s.id }
func (s *sessionScanner) SessionFiles() ([]agent.SessionFile, error) { return s.files, nil }
func (s *sessionScanner) SessionDays(path string, _ *time.Location) ([]agent.DayUsage, error) {
	s.reads[path]++
	if s.bad[path] {
		return nil, errors.New("unreadable")
	}
	return s.days[path], nil
}

// A scanned agent's card sums every session file by day, whatever hostd's task rows say:
// today holds only today's tokens, 7d today and the six days before, all every day. A rescan
// reads only changed files, forgets vanished ones, and keeps the last reading of a file that
// cannot be read (reporting it).
func TestScanSessionsFeedsTheCards(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 12, 21, 19, 0, 0, 0, time.UTC)
	t0 := now.Add(-time.Hour)
	s := &sessionScanner{id: "claude", reads: map[string]int{},
		files: []agent.SessionFile{{Path: "a", ModTime: t0, Size: 10}, {Path: "b", ModTime: t0, Size: 20}},
		days: map[string][]agent.DayUsage{
			"a": {{Day: "2026-12-10", OutputTokens: 1000}, {Day: "2026-12-20", OutputTokens: 100, InputTokens: 5, CacheReadTokens: 95}},
			"b": {{Day: "2026-12-21", OutputTokens: 10, InputTokens: 1, CacheReadTokens: 9}},
		}}
	repo := &memRepo{rows: []domain.AgentUsage{{TaskID: "t", Provider: "claude", OutputTokens: 999999}}}
	tr := NewTracker(repo, nil, fixed)
	if err := tr.ScanSessions(ctx, []agent.Provider{s, fakeProvider{}}, time.UTC); err != nil {
		t.Fatal(err)
	}
	output := func(p Period) int64 {
		t.Helper()
		got, err := tr.Cards(ctx, p, now, []AgentInfo{{Provider: "claude"}})
		if err != nil {
			t.Fatal(err)
		}
		return got.Agents[0].Totals.OutputTokens
	}
	if o7, oall, otoday := output(Period7Days), output(PeriodAll), output(PeriodToday); otoday != 10 || o7 != 110 || oall != 1110 {
		t.Fatalf("output today %d, 7d %d, all %d; want 10, 110, 1110", otoday, o7, oall)
	}
	got, _ := tr.Cards(ctx, Period7Days, now, []AgentInfo{{Provider: "claude"}})
	if h := got.Agents[0].Totals.CacheHitPercent; h == nil || *h != 94.5 {
		t.Fatalf("cache hit %v, want 94.5 (104 of 110 input)", h)
	}

	s.files = []agent.SessionFile{{Path: "a", ModTime: t0, Size: 10}, {Path: "b", ModTime: now, Size: 30}}
	s.days["b"] = []agent.DayUsage{{Day: "2026-12-21", OutputTokens: 50}}
	if err := tr.ScanSessions(ctx, []agent.Provider{s}, time.UTC); err != nil {
		t.Fatal(err)
	}
	if s.reads["a"] != 1 || s.reads["b"] != 2 || output(PeriodToday) != 50 {
		t.Fatalf("reads %v, today %d; want a read once, b twice, today 50", s.reads, output(PeriodToday))
	}

	s.files = []agent.SessionFile{{Path: "b", ModTime: now.Add(time.Minute), Size: 40}}
	s.bad = map[string]bool{"b": true}
	err := tr.ScanSessions(ctx, []agent.Provider{s}, time.UTC)
	if err == nil || !strings.Contains(err.Error(), "claude: 1 of 1 session files") {
		t.Fatalf("err = %v", err)
	}
	if output(PeriodAll) != 50 {
		t.Fatalf("all %d, want 50 (a gone, b's last reading kept)", output(PeriodAll))
	}
}
