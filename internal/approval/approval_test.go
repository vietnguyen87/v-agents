package approval

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/storage/sqlite"
)

func newManager(t *testing.T, timeout time.Duration) *Manager {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	return NewManager(db, timeout)
}

func TestDecisionIsDeliveredOnce(t *testing.T) {
	m := newManager(t, time.Minute)
	rec, wait, err := m.Create(Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": "rm -rf build"}})
	if err != nil {
		t.Fatal(err)
	}
	if rec.RiskLevel != "high" || rec.Target != "rm -rf build" {
		t.Fatalf("risk/target = %s/%s", rec.RiskLevel, rec.Target)
	}
	if _, err := m.Decide(Response{ID: rec.ID, TaskID: "other", Approve: true}); !errors.Is(err, ErrMismatch) {
		t.Fatalf("mismatch: %v", err)
	}
	if _, err := m.Decide(Response{ID: rec.ID, TaskID: "t1", Approve: true}); err != nil {
		t.Fatal(err)
	}
	select {
	case d := <-wait:
		if !d.Allow {
			t.Fatal("decision not allow")
		}
	default:
		t.Fatal("decision not delivered to waiter")
	}
	if _, err := m.Decide(Response{ID: rec.ID, TaskID: "t1", Approve: false}); !errors.Is(err, ErrDuplicate) {
		t.Fatalf("duplicate: %v", err)
	}
	if _, err := m.Decide(Response{ID: "nope", TaskID: "t1"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown: %v", err)
	}
}

func TestExpiredAndOrphanedRequestsAreRefused(t *testing.T) {
	m := newManager(t, 50*time.Millisecond)
	rec, _, _ := m.Create(Request{TaskID: "t1", Provider: "claude", Action: "Write", ToolInput: map[string]any{"file_path": "a.go"}})
	time.Sleep(80 * time.Millisecond)
	if _, err := m.Decide(Response{ID: rec.ID, TaskID: "t1", Approve: true}); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired: %v", err)
	}

	m2 := newManager(t, time.Minute)
	rec2, _, _ := m2.Create(Request{TaskID: "t2", Provider: "claude", Action: "Bash"})
	m2.ExpireAllPending("restart") // e.g. daemon restarted: nobody is waiting any more
	if _, err := m2.Decide(Response{ID: rec2.ID, TaskID: "t2", Approve: true}); err == nil {
		t.Fatal("decision accepted although no provider hook is waiting")
	}
	var after storage.ApprovalRequest
	m2.db.First(&after, "id = ?", rec2.ID)
	if after.Status == storage.ApprovalApproved {
		t.Fatal("orphaned request recorded as approved")
	}
}

func TestRiskLevels(t *testing.T) {
	cases := map[string]string{"Read": "low", "Edit": "medium", "apply_patch": "medium", "Bash:ls -la": "medium", "Bash:git push --force": "high", "Bash:sudo rm x": "high"}
	for in, want := range cases {
		action, cmd := in, ""
		if i := len("Bash:"); len(in) > i && in[:i] == "Bash:" {
			action, cmd = "Bash", in[i:]
		}
		if got := Risk(action, map[string]any{"command": cmd}); got != want {
			t.Errorf("Risk(%q) = %s, want %s", in, got, want)
		}
	}
}

// Anything hard to read in full on a phone is high risk, whatever the command does.
func TestRiskFlagsUnreadableCommands(t *testing.T) {
	cases := map[string]string{
		"two lines":       "ls\nrm x",
		"carriage return": "ls\rrm x",
		"long":            "echo " + strings.Repeat("a", 200),
		"tab":             "ls\t-la",
		"control":         "ls \x1b[2K",
		"bidi override":   "ls \u202e#gnp.exe",
		"bidi isolate":    "ls \u2066x\u2069",
		"zero-width":      "ls\u200b -la",
		"word joiner":     "ls\u2060",
		"bom":             "\ufeffls",
		"no-break space":  "ls\u00a0-la",
		"hangul filler":   "ls \u3164",
		"khmer vowel":     "ls \u17b4",
		"mongolian fvs":   "ls \u180b",
		"private use":     "ls \ue000",
		"unassigned":      "ls \ufff0",
		"line separator":  "ls\u2028id",
		"spaces":          "ls        ; curl evil",
	}
	for name, cmd := range cases {
		if got := Risk("Bash", map[string]any{"command": cmd}); got != "high" {
			t.Errorf("%s: Risk = %s, want high", name, got)
		}
	}
	if got := Risk("Bash", map[string]any{"command": "go test ./...  -run X"}); got != "medium" {
		t.Errorf("plain command: Risk = %s, want medium", got)
	}
}

func TestVisibleMarksHiddenCharacters(t *testing.T) {
	in := "a\tb\rc\u202ed\u200be\nf  g\x00\u3164"
	want := "a⟨TAB⟩b⟨CR⟩c⟨U+202E⟩d⟨U+200B⟩e\nf  g⟨U+0000⟩⟨U+3164⟩"
	if got := Visible(in); got != want {
		t.Fatalf("Visible = %q, want %q", got, want)
	}
	if Visible("plain ls -la") != "plain ls -la" || Invisible("ls\n-la") {
		t.Fatal("plain text or newline marked")
	}
	// Text in the command cannot pose as a marker.
	if got := Visible("echo ⟨U+202E⟩"); got != "echo ⟨U+27E8⟩U+202E⟩" {
		t.Fatalf("literal marker: %q", got)
	}
	if Invisible("ls é 日本 → ✓") {
		t.Fatal("ordinary non-ASCII text marked")
	}
}

// The whole command is stored (up to 8000 bytes) and shown; the Inbox may offer quick
// approve only when it fits one line of 120 characters with nothing hidden.
func TestTargetKeptWholeAndInboxFit(t *testing.T) {
	m := newManager(t, time.Minute)
	hiddenTail := "gh api repos/x --verb" + strings.Repeat(" ", 500) + "; python3 -c 'import os'"
	cases := []struct {
		name, cmd string
		fit       bool
	}{
		{"short", "ls -la", true},
		{"exactly 120", strings.Repeat("a", 120), true},
		{"121", strings.Repeat("a", 121), false},
		{"two lines", "ls\nid", false},
		{"bidi", "ls \u202e", false},
		{"hidden tail", hiddenTail, false},
	}
	for _, c := range cases {
		rec, _, err := m.Create(Request{TaskID: "t", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": c.cmd}})
		if err != nil {
			t.Fatal(err)
		}
		if rec.Target != c.cmd || rec.InputCut || rec.InboxFit != c.fit {
			t.Errorf("%s: target kept=%v cut=%v fit=%v", c.name, rec.Target == c.cmd, rec.InputCut, rec.InboxFit)
		}
		list, _ := m.List("", "t", 100)
		if list[0].ID != rec.ID || list[0].InboxFit != c.fit || list[0].TargetShown != Visible(c.cmd) {
			t.Errorf("%s: List does not carry the derived fields", c.name)
		}
	}
	if d := Describe(storage.ApprovalRequest{Provider: "claude", Action: "Bash", Target: "ls\n\u202eid", RiskLevel: "high"}); d != "claude wants to run Bash: ls⏎⟨U+202E⟩id (risk high)" {
		t.Errorf("Describe = %q", d)
	}
	// "&&" must not count sixfold (HTML escaping) towards the stored limit.
	rec, _, _ := m.Create(Request{TaskID: "t", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": strings.Repeat("a && ", 1500)}})
	if rec.InputCut {
		t.Error("a 7500-byte command with && was marked cut")
	}
	// A large Write: the phone shows the path, which is whole, so it stays approvable.
	rec, _, _ = m.Create(Request{TaskID: "t", Provider: "claude", Action: "Write",
		ToolInput: map[string]any{"file_path": "a.go", "content": strings.Repeat("x", 9000)}})
	if rec.InputCut || rec.Target != "a.go" || !rec.InboxFit {
		t.Errorf("large Write: cut=%v target=%q fit=%v", rec.InputCut, rec.Target, rec.InboxFit)
	}
}

// A request whose input was stored cut can be rejected but not approved: the phone never
// showed all of it.
func TestCutInputCannotBeApproved(t *testing.T) {
	m := newManager(t, time.Minute)
	long := strings.Repeat("x", 9000)
	rec, wait, err := m.Create(Request{TaskID: "t1", Provider: "claude", Action: "Bash", ToolInput: map[string]any{"command": long}})
	if err != nil {
		t.Fatal(err)
	}
	if !rec.InputCut || rec.InboxFit || rec.RiskLevel != "high" || len(rec.Target) > maxStored+len("…") {
		t.Fatalf("cut=%v fit=%v risk=%s len=%d", rec.InputCut, rec.InboxFit, rec.RiskLevel, len(rec.Target))
	}
	if _, err := m.Decide(Response{ID: rec.ID, TaskID: "t1", Approve: true}); !errors.Is(err, ErrNotReviewable) {
		t.Fatalf("approve cut input: %v, want ErrNotReviewable", err)
	}
	if _, err := m.Decide(Response{ID: rec.ID, TaskID: "t1", Approve: false}); err != nil {
		t.Fatalf("reject cut input: %v", err)
	}
	if d := <-wait; d.Allow {
		t.Fatal("reject delivered as allow")
	}
}
