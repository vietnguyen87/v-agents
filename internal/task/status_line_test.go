package task

import (
	"context"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/terminal"
)

// Claude launches get hostd's status line command, which runs the owner's own status line
// command when one is configured; other providers get it too and may ignore it.
func TestLaunchGivesTheStatusLineCommand(t *testing.T) {
	for _, c := range []struct{ owner, want string }{
		{"", terminal.ShellQuote("/usr/local/bin/hostd") + " statusline"},
		{"node ~/.claude/statusline.cjs", terminal.ShellQuote("/usr/local/bin/hostd") + " statusline --run " + terminal.ShellQuote("node ~/.claude/statusline.cjs")},
	} {
		m := newTestManager(t, func(_ *Deps, o *Options) { o.ClaudeStatuslineCommand = c.owner })
		startedTask(t, m, "x")
		ls := providersOf(m).byID["claude"].(*fakeProvider).launches
		if len(ls) != 1 || ls[0].StatusLineCommand != c.want {
			t.Fatalf("owner %q: status line command %q, want %q", c.owner, ls[0].StatusLineCommand, c.want)
		}
	}
}

const statusLimits = `{"five_hour":{"used_percentage":9,"resets_at":1797762600},"seven_day":{"used_percentage":11,"resets_at":1798074000}}`

// A StatusLine event stores the two windows as Claude's plan limits, observed now, and is
// not task activity: the task's last activity stays, and the quiet alert still fires on time.
func TestStatusLineSavesLimitsAndIsNotActivity(t *testing.T) {
	m, clk := newStallManager(t)
	tk, _ := startedTask(t, m, "x")
	hookTokenFor(t, m, tk.ID)
	before := worldOf(m).task(tk.ID).LastActivityAt
	events := len(worldOf(m).events)

	clk.Advance(testStallAfter - time.Minute)
	if _, err := m.HandleHook(context.Background(), "claude", "StatusLine", tk.ID, testHookToken, []byte(statusLimits)); err != nil {
		t.Fatal(err)
	}
	got := usageOf(m).limits["claude"]
	want := []agent.Limit{
		{Window: "five_hour", UsedPercent: 9, WindowMinutes: 300, ResetsAt: time.Unix(1797762600, 0).UTC(), ObservedAt: clk.Now()},
		{Window: "seven_day", UsedPercent: 11, WindowMinutes: 10080, ResetsAt: time.Unix(1798074000, 0).UTC(), ObservedAt: clk.Now()},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("limits %+v\nwant   %+v", got, want)
	}
	if after := worldOf(m).task(tk.ID).LastActivityAt; !after.Equal(before) {
		t.Fatalf("last activity moved %v → %v", before, after)
	}
	if n := len(worldOf(m).events); n != events {
		t.Fatalf("%d events written by a status line refresh", n-events)
	}
	clk.Advance(time.Minute)
	polls(m, clk, 2)
	if n := len(stalledEvents(t, m, tk.ID)); n != 1 {
		t.Fatalf("%d quiet alerts: a status line refresh must not count as activity", n)
	}
}

// A bad token is refused; a window missing, null or without numbers is no reading.
func TestStatusLineRefusalsAndMissingWindows(t *testing.T) {
	m := newTestManager(t)
	tk, _ := startedTask(t, m, "x")
	hookTokenFor(t, m, tk.ID)
	if _, err := m.HandleHook(context.Background(), "claude", "StatusLine", tk.ID, "wrong", []byte(statusLimits)); err == nil {
		t.Fatal("wrong token accepted")
	}
	for _, body := range []string{`{}`, `{"five_hour":null}`, `{"five_hour":{"resets_at":5}}`, `{"seven_day":{"used_percentage":3}}`} {
		if _, err := m.HandleHook(context.Background(), "claude", "StatusLine", tk.ID, testHookToken, []byte(body)); err != nil {
			t.Fatalf("%s: %v", body, err)
		}
	}
	if got := usageOf(m).limits["claude"]; len(got) != 0 {
		t.Fatalf("limits %+v from empty readings", got)
	}
}
