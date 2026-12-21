package codex

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
)

// appServerReply is the answer codex-cli 0.177.3 gave to account/rateLimits/read, trimmed.
const appServerReply = `{"ordinaryUsageAllowed":true,"rateLimits":{"limitId":"codex","limitName":null,
"primary":{"usedPercent":0,"windowDurationMins":300,"resetsAt":1797872346},
"secondary":{"usedPercent":2,"windowDurationMins":10080,"resetsAt":1798333112},
"credits":{"hasCredits":false,"unlimited":false,"balance":"0"},"planType":"plus"},"accountId":"a"}`

// The handshake goes out first, notifications and the initialize reply are skipped, and the
// request's result is returned.
func TestAskRateLimits(t *testing.T) {
	var sent bytes.Buffer
	replies := strings.Join([]string{
		`{"id":1,"result":{"userAgent":"x"}}`,
		`{"method":"account/rateLimits/updated","params":{}}`,
		`not json`,
		`{"id":2,"result":` + strings.ReplaceAll(appServerReply, "\n", "") + `}`,
	}, "\n") + "\n"
	got, err := askRateLimits(&sent, strings.NewReader(replies))
	if err != nil || !strings.Contains(string(got), `"limitId":"codex"`) {
		t.Fatalf("result %s, %v", got, err)
	}
	lines := strings.Split(strings.TrimSpace(sent.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[0], `"initialize"`) || !strings.Contains(lines[2], `"account/rateLimits/read"`) {
		t.Fatalf("sent %q", lines)
	}
	if _, err := askRateLimits(&sent, strings.NewReader(`{"id":2,"error":{"message":"not signed in"}}`+"\n")); err == nil || err.Error() != "not signed in" {
		t.Fatalf("error reply: %v", err)
	}
	if _, err := askRateLimits(&sent, strings.NewReader(`{"id":1,"result":{}}`+"\n")); err == nil {
		t.Fatal("no answer must be an error")
	}
}

// Both windows come back under the rollout's names, observed now; an incomplete window or an
// unknown shape is no reading.
func TestAppServerLimits(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	want := []agent.Limit{
		{Window: "primary", UsedPercent: 0, WindowMinutes: 300, ResetsAt: time.Unix(1797872346, 0).UTC(), ObservedAt: now},
		{Window: "secondary", UsedPercent: 2, WindowMinutes: 10080, ResetsAt: time.Unix(1798333112, 0).UTC(), ObservedAt: now},
	}
	if got := appServerLimits([]byte(appServerReply), now); !slices.Equal(got, want) {
		t.Fatalf("limits %+v\nwant %+v", got, want)
	}
	for _, raw := range []string{
		`{"rateLimits":null}`, `{}`, `"x"`,
		`{"rateLimits":{"primary":{"windowDurationMins":300,"resetsAt":5}}}`,
		`{"rateLimits":{"primary":{"usedPercent":1,"resetsAt":5}}}`,
		`{"rateLimits":{"primary":{"usedPercent":1,"windowDurationMins":300}}}`,
	} {
		if got := appServerLimits([]byte(raw), now); got != nil {
			t.Errorf("%s: %+v, want none", raw, got)
		}
	}
}

// FetchLimits runs `<path> app-server` and reads its answer; a missing executable is no
// reading, not an error.
func TestFetchLimitsRunsTheAppServer(t *testing.T) {
	dir := t.TempDir()
	script := filepath.Join(dir, "codex")
	body := "#!/bin/sh\n[ \"$1\" = app-server ] || exit 3\nwhile read -r line; do case \"$line\" in *rateLimits/read*) printf '%s\\n' '{\"id\":2,\"result\":" +
		strings.ReplaceAll(appServerReply, "\n", "") + "}';; esac; done\n"
	if err := os.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	got, err := (&Provider{Path: script}).FetchLimits(context.Background())
	if err != nil || len(got) != 2 || got[1].UsedPercent != 2 {
		t.Fatalf("limits %+v, %v", got, err)
	}
	if got, err := (&Provider{Path: filepath.Join(dir, "none")}).FetchLimits(context.Background()); got != nil || err != nil {
		t.Fatalf("missing codex: %+v, %v", got, err)
	}
}
