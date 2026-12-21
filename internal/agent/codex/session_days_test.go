package codex

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
)

// token_count totals are cumulative, so each event adds its growth to the local day of its
// timestamp: an event just before and one just after Saigon midnight land on two days;
// uncached input excludes the cached part; a repeated total adds nothing and a total that
// restarted adds nothing until it grows again.
func TestSessionDaysSplitsCumulativeTotalsByDay(t *testing.T) {
	saigon := time.FixedZone("ICT", 7*3600)
	path := writeRollout(t,
		`{"timestamp":"2026-12-20T16:00:00Z","type":"turn_context","payload":{"model":"gpt-6.3-astra"}}`,
		tokenCount("2026-12-20T16:58:00Z", 100, 60, 10, "null"),
		tokenCount("2026-12-20T16:59:00Z", 100, 60, 10, "null"),
		tokenCount("2026-12-20T17:01:00Z", 250, 160, 25, limitsJSON),
		tokenCount("2026-12-20T17:02:00Z", 5, 0, 1, "null"),
		tokenCount("2026-12-20T17:03:00Z", 9, 2, 3, "null"),
		strings.Repeat("x", maxRolloutLine+10),
	)
	got, err := (&Provider{}).SessionDays(path, saigon)
	if err != nil {
		t.Fatal(err)
	}
	want := []agent.DayUsage{
		{Day: "2026-12-20", InputTokens: 40, OutputTokens: 10, CacheReadTokens: 60},
		{Day: "2026-12-21", InputTokens: 50 + 2, OutputTokens: 15 + 2, CacheReadTokens: 100 + 2},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("days %+v\nwant %+v", got, want)
	}
	files, err := (&Provider{}).SessionFiles()
	if err != nil || len(files) != 1 || files[0].Size == 0 || !strings.HasSuffix(files[0].Path, "rollout-2026-12-07T10-40-48-abc.jsonl") {
		t.Fatalf("files %+v, %v", files, err)
	}
	if _, err := (&Provider{}).SessionDays("/etc/hosts", saigon); err == nil {
		t.Fatal("a path outside the sessions directory was read")
	}
}
