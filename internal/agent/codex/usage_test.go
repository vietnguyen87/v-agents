package codex

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
)

// tokenCount renders a rollout token_count line like codex-cli 0.177.3 writes; limits is
// the raw rate_limits value ("null" for none).
func tokenCount(ts string, input, cached, output int64, limits string) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{"total_token_usage":`+
		`{"input_tokens":%d,"cached_input_tokens":%d,"cache_write_input_tokens":0,"output_tokens":%d,"reasoning_output_tokens":7,"total_tokens":%d},`+
		`"last_token_usage":{"input_tokens":1,"cached_input_tokens":0,"output_tokens":1},"model_context_window":258400},"rate_limits":%s}}`,
		ts, input, cached, output, input+output, limits)
}

const limitsJSON = `{"limit_id":"codex","primary":{"used_percent":12.0,"window_minutes":300,"resets_at":1797746312},` +
	`"secondary":{"used_percent":2.5,"window_minutes":10080,"resets_at":1798333112},"plan_type":"plus"}`

func writeRollout(t *testing.T, lines ...string) string {
	t.Helper()
	path := filepath.Join(sessionsDir(t), "rollout-2026-12-07T10-40-48-abc.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// total_token_usage is cumulative, so the last event is the session's usage (never a sum).
// input_tokens includes cached_input_tokens; reasoning_output_tokens is already inside
// output_tokens (checked on a real codex-cli 0.177.3 rollout: total = input + output).
// The limit reading is the last one that is not null, observed at its line's timestamp.
func TestRolloutUsageLastEventWins(t *testing.T) {
	path := writeRollout(t,
		`{"timestamp":"2026-12-07T09:40:00Z","type":"session_meta","payload":{"originator":"codex-tui"}}`,
		`{"timestamp":"2026-12-07T09:40:01Z","type":"turn_context","payload":{"model":"gpt-6.2","cwd":"/w"}}`,
		tokenCount("2026-12-07T09:40:05Z", 14146, 9856, 91, limitsJSON),
		`{"type":"event_msg","payload":{"type":"token_count"`, // malformed
		`{"timestamp":"2026-12-07T09:41:00Z","type":"response_item","payload":{"type":"message","text":"`+strings.Repeat("x", maxRolloutLine)+`"}}`,
		`{"timestamp":"2026-12-07T09:42:01Z","type":"turn_context","payload":{"model":"gpt-6.3-astra","cwd":"/w"}}`,
		tokenCount("2026-12-07T09:42:30Z", 20000, 15000, 300, "null"),
	)
	u, err := (&Provider{}).Usage(agent.UsageSource{TranscriptPath: path})
	if err != nil || u == nil {
		t.Fatalf("usage = %+v, %v", u, err)
	}
	if u.InputTokens != 5000 || u.CacheReadTokens != 15000 || u.OutputTokens != 300 || u.CacheCreationTokens != 0 {
		t.Errorf("tokens = %+v, want the last event with uncached input 5000", u)
	}
	if u.CostUSD != nil || u.Source != "codex rollout" {
		t.Errorf("cost %v source %q: Codex reports no cost", u.CostUSD, u.Source)
	}
	if u.SourceFile != "rollout-2026-12-07T10-40-48-abc.jsonl" {
		t.Errorf("source file = %q, want the rollout's name (its counts are cumulative)", u.SourceFile)
	}
	want := agent.ModelUsage{Model: "gpt-6.3-astra", InputTokens: 5000, OutputTokens: 300, CacheReadTokens: 15000}
	if len(u.ByModel) != 1 || u.ByModel[0] != want {
		t.Errorf("by model = %+v, want the last turn_context model with every token", u.ByModel)
	}
	obs := time.Date(2026, 12, 7, 9, 40, 5, 0, time.UTC)
	wantLimits := []agent.Limit{
		{Window: "primary", UsedPercent: 12, WindowMinutes: 300, ResetsAt: time.Unix(1797746312, 0).UTC(), ObservedAt: obs},
		{Window: "secondary", UsedPercent: 2.5, WindowMinutes: 10080, ResetsAt: time.Unix(1798333112, 0).UTC(), ObservedAt: obs},
	}
	if fmt.Sprint(u.Limits) != fmt.Sprint(wantLimits) {
		t.Errorf("limits = %+v\nwant     %+v", u.Limits, wantLimits)
	}
}

// A window that is null or missing is no reading, never 0 %; cached input above input
// floors uncached input at 0; no turn_context leaves the model split empty.
func TestRolloutUsageMissingParts(t *testing.T) {
	path := writeRollout(t,
		tokenCount("2026-12-07T09:40:05Z", 10, 50, 3, `{"primary":null,"secondary":{"used_percent":40,"window_minutes":10080,"resets_at":1798333112}}`))
	u, err := (&Provider{}).Usage(agent.UsageSource{TranscriptPath: path})
	if err != nil || u == nil {
		t.Fatalf("usage = %+v, %v", u, err)
	}
	if u.InputTokens != 0 || u.CacheReadTokens != 50 {
		t.Errorf("input %d cache %d, want 0 and 50", u.InputTokens, u.CacheReadTokens)
	}
	if len(u.ByModel) != 0 {
		t.Errorf("by model = %+v, want none without a turn_context", u.ByModel)
	}
	if len(u.Limits) != 1 || u.Limits[0].Window != "secondary" || u.Limits[0].UsedPercent != 40 {
		t.Errorf("limits = %+v, want only secondary", u.Limits)
	}
}

func TestRolloutUsageWithoutTokenCount(t *testing.T) {
	path := writeRollout(t, `{"timestamp":"2026-12-07T09:40:01Z","type":"turn_context","payload":{"model":"gpt-6.3-astra"}}`,
		`{"type":"event_msg","payload":{"type":"token_count","info":null,"rate_limits":null}}`)
	if u, err := (&Provider{}).Usage(agent.UsageSource{TranscriptPath: path}); err != nil || u != nil {
		t.Fatalf("usage = %+v, %v; want none", u, err)
	}
}

func TestRolloutUsageOutsideSessionsRejected(t *testing.T) {
	sessionsDir(t)
	f := filepath.Join(t.TempDir(), "rollout-evil.jsonl")
	os.WriteFile(f, []byte(tokenCount("2026-12-07T09:40:05Z", 1, 0, 1, "null")+"\n"), 0o600)
	if _, err := (&Provider{}).Usage(agent.UsageSource{TranscriptPath: f}); err == nil {
		t.Fatal("rollout outside $CODEX_HOME/sessions accepted")
	}
}

// Headless `codex exec --json` turns are summed, with input counted the same way as the
// rollout: uncached only.
func TestHeadlessUsageUncachedInput(t *testing.T) {
	log := filepath.Join(t.TempDir(), "s.jsonl")
	os.WriteFile(log, []byte(`{"type":"thread.started","thread_id":"th"}
{"type":"turn.completed","usage":{"input_tokens":100,"cached_input_tokens":60,"output_tokens":5}}
{"type":"turn.completed","usage":{"input_tokens":30,"cached_input_tokens":40,"output_tokens":2}}
`), 0o600)
	u, err := (&Provider{}).Usage(agent.UsageSource{LogPath: log})
	if err != nil || u == nil || u.InputTokens != 40 || u.CacheReadTokens != 100 || u.OutputTokens != 7 || u.Source != "codex exec --json" ||
		u.SourceFile != "" { // one run's own counts, not cumulative over resumes
		t.Fatalf("usage = %+v, %v; want input 40 (100-60, 30-40 floored), cache 100, output 7", u, err)
	}
}

// The newest rollout by write time holds the account's latest limits, whichever day folder
// it is in; a newest rollout without limits is no reading.
func TestLocalLimitsReadTheNewestRollout(t *testing.T) {
	day := sessionsDir(t) // $CODEX_HOME/sessions/2026/12/07
	older := filepath.Join(filepath.Dir(day), "06", "rollout-2026-12-06T08-00-00-old.jsonl")
	if err := os.MkdirAll(filepath.Dir(older), 0o755); err != nil {
		t.Fatal(err)
	}
	stale := `{"primary":{"used_percent":80,"window_minutes":300,"resets_at":1797746312}}`
	os.WriteFile(older, []byte(tokenCount("2026-12-06T08:00:01Z", 1, 0, 1, stale)+"\n"), 0o600)
	newer := writeRollout(t, tokenCount("2026-12-07T09:40:05Z", 1, 0, 1, limitsJSON))
	os.Chtimes(older, time.Now().Add(-time.Hour), time.Now().Add(-time.Hour))

	got, err := (&Provider{}).LocalLimits()
	if err != nil || len(got) != 2 || got[0].UsedPercent != 12 || got[1].UsedPercent != 2.5 {
		t.Fatalf("limits %+v, %v; want the newer rollout's", got, err)
	}

	os.WriteFile(newer, []byte(tokenCount("2026-12-07T09:40:05Z", 1, 0, 1, "null")+"\n"), 0o600)
	if got, err := (&Provider{}).LocalLimits(); err != nil || got != nil {
		t.Fatalf("limits %+v, %v; want none from a newest rollout without limits", got, err)
	}
}

func TestLocalLimitsWithoutSessions(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir())
	if got, err := (&Provider{}).LocalLimits(); err != nil || got != nil {
		t.Fatalf("limits %+v, %v; want none", got, err)
	}
}
