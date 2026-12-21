package claude

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/agent/hookclient"
)

// usageCache renders ~/.claude.json as Claude Code 2.1.334 writes it, trimmed: the signed-in
// account and the cached usage, whose utilization mixes objects, nulls and other values.
func usageCache(signedIn, cachedFor string) string {
	return `{"numStartups":12,"oauthAccount":{"accountUuid":"` + signedIn + `","emailAddress":"x@example.com"},
	"cachedUsageUtilization":{"fetchedAtMs":1797820869011,"accountUuid":"` + cachedFor + `","utilization":{
	"five_hour":{"utilization":2,"utilization_precise":1.3,"resets_at":"2026-12-21T05:40:00+00:00","limit_dollars":null},
	"seven_day":{"utilization":12,"utilization_precise":12,"resets_at":"2026-12-24T01:00:00+00:00"},
	"seven_day_opus":null,"member_dashboard_available":false,
	"limits":[{"kind":"session","percent":2,"resets_at":"2026-12-21T05:40:00+00:00"}]}}}`
}

func writeClaudeJSON(t *testing.T, body string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	if body != "" {
		if err := os.WriteFile(filepath.Join(home, ".claude.json"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// The five-hour and weekly windows are read under the status line's names, observed when
// Claude Code fetched them, not when hostd read the file.
func TestLocalLimitsReadsClaudeCodesUsageCache(t *testing.T) {
	writeClaudeJSON(t, usageCache("acc-1", "acc-1"))
	got, err := (&Provider{}).LocalLimits()
	if err != nil {
		t.Fatal(err)
	}
	seen := time.UnixMilli(1797820869011).UTC()
	want := []agent.Limit{
		{Window: "five_hour", UsedPercent: 2, WindowMinutes: 300, ResetsAt: time.Date(2026, 12, 21, 5, 40, 0, 0, time.UTC), ObservedAt: seen},
		{Window: "seven_day", UsedPercent: 12, WindowMinutes: 10080, ResetsAt: time.Date(2026, 12, 24, 1, 0, 0, 0, time.UTC), ObservedAt: seen},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("limits %+v\nwant %+v", got, want)
	}
}

// No reading: no file, a cache of another account than the signed-in one, no cache, or a
// format this reader does not know. None of these is an error.
func TestLocalLimitsWithoutAUsableCache(t *testing.T) {
	for name, body := range map[string]string{
		"no file":         "",
		"other account":   usageCache("acc-2", "acc-1"),
		"no account id":   usageCache("", ""),
		"no cache":        `{"oauthAccount":{"accountUuid":"acc-1"}}`,
		"not JSON":        `{"oauthAccount":`,
		"windows changed": `{"oauthAccount":{"accountUuid":"a"},"cachedUsageUtilization":{"fetchedAtMs":1,"accountUuid":"a","utilization":{"five_hour":"2%","seven_day":{"utilization":3,"resets_at":"Thursday"}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			writeClaudeJSON(t, body)
			if got, err := (&Provider{}).LocalLimits(); err != nil || got != nil {
				t.Fatalf("limits %+v, %v; want none", got, err)
			}
		})
	}
}

// The status line file of Claude sessions hostd did not start is read with the cache: both
// readings come back, and the limit store keeps the newer one of each window. A missing
// file leaves the cache's reading alone.
func TestLocalLimitsAddsTheStatusLineFile(t *testing.T) {
	writeClaudeJSON(t, usageCache("acc-1", "acc-1"))
	path := filepath.Join(t.TempDir(), hookclient.LimitsFileName)
	seen := time.Date(2026, 12, 21, 6, 30, 0, 0, time.UTC)
	if err := hookclient.WriteLimitsFile(path, []byte(`{"five_hour":{"used_percentage":7,"resets_at":1797850800}}`), seen); err != nil {
		t.Fatal(err)
	}
	got, err := (&Provider{StatusLineFile: path}).LocalLimits()
	if err != nil || len(got) != 3 {
		t.Fatalf("limits %+v, %v; want the cache's two windows and the file's one", got, err)
	}
	want := agent.Limit{Window: "five_hour", UsedPercent: 7, WindowMinutes: 300, ResetsAt: time.Unix(1797850800, 0).UTC(), ObservedAt: seen}
	if got[2] != want {
		t.Fatalf("file reading %+v\nwant %+v", got[2], want)
	}
	if got, err := (&Provider{StatusLineFile: path + ".none"}).LocalLimits(); err != nil || len(got) != 2 {
		t.Fatalf("without the file: %+v, %v", got, err)
	}
}
