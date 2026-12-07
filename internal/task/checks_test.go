package task

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-ai-workspace/internal/agent"
	"personal-ai-workspace/internal/agent/claude"
	"personal-ai-workspace/internal/agent/codex"
	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/notification"
	"personal-ai-workspace/internal/storage"
)

// newCheckManager is newHookManager with real providers and a task working in a repo.
func newCheckManager(t *testing.T, provider string) (*Manager, *event.Bus, *notification.Inbox, string) {
	t.Helper()
	m, bus, inbox := newHookManager(t)
	m.reg = agent.NewRegistry()
	m.reg.Register(&claude.Provider{})
	m.reg.Register(&codex.Provider{})
	repo, base := repoWithCommit(t)
	addHookTask(t, m, "c", storage.StatusRunning)
	m.db.Model(&storage.Task{}).Where("id = ?", "c").Updates(map[string]any{"working_dir": repo, "base_commit": base, "provider": provider})
	return m, bus, inbox, repo
}

func hook(t *testing.T, m *Manager, provider, ev string, payload map[string]any) {
	t.Helper()
	body, _ := json.Marshal(payload)
	if _, err := m.HandleHook(context.Background(), provider, ev, "c", testHookToken, body); err != nil {
		t.Fatal(err)
	}
}

func bash(id, cmd string) map[string]any {
	return map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": cmd}, "tool_use_id": id, "duration_ms": 1500}
}

func bashFail(id, cmd, errText string) map[string]any {
	p := bash(id, cmd)
	p["error"], p["is_interrupt"] = errText, false
	return p
}

func checkRows(t *testing.T, m *Manager) []storage.CheckRun {
	t.Helper()
	var rows []storage.CheckRun
	m.db.Where("task_id = ?", "c").Order("created_at ASC").Find(&rows)
	return rows
}

func TestClaudeHooksRecordCheckRuns(t *testing.T) {
	m, bus, inbox, _ := newCheckManager(t, "claude")
	secret := "sk-" + strings.Repeat("Z", 30)
	hook(t, m, "claude", "PostToolUse", bash("t1", `cd /x && go test ./...`))
	hook(t, m, "claude", "PostToolUseFailure", bashFail("t2", "go build ./...", "Exit code 2\n"+strings.Repeat("x", 3000)+"\nkey "+secret))
	hook(t, m, "claude", "PostToolUse", bash("t3", "go test ./... 2>&1 | tail -5"))
	hook(t, m, "claude", "PostToolUse", bash("t4", "ls -la"))
	hook(t, m, "claude", "PostToolUseFailure", bashFail("t5", "go test ./...", "Command denied"))
	hook(t, m, "claude", "PostToolUse", bash("t1", `cd /x && go test ./...`)) // the same item again
	hook(t, m, "claude", "PostToolUse", bash("t6", `PGPASSWORD=s3cr3t go vet ./...`))
	// After a cd, a non-zero status may be the cd's: unknown, not a failed check.
	hook(t, m, "claude", "PostToolUseFailure", bashFail("t7", "cd /missing && go build ./cmd", "Exit code 1\ncd: no such file"))

	rows := checkRows(t, m)
	if len(rows) != 5 {
		t.Fatalf("rows = %+v", rows)
	}
	pass, fail, unknown, vet := rows[0], rows[1], rows[2], rows[3]
	if cdFail := rows[4]; cdFail.Result != storage.CheckUnknown || cdFail.ExitCode != nil || cdFail.OutputTail != "" {
		t.Fatalf("failed run after cd = %+v", cdFail)
	}
	if pass.Result != storage.CheckPass || *pass.ExitCode != 0 || pass.CheckText != "go test ./..." || pass.OutputTail != "" ||
		pass.SessionID != "s-c" || pass.DurationMs != 1500 || pass.Fingerprint == "" || pass.RecordedHead == "" {
		t.Fatalf("pass = %+v", pass)
	}
	if fail.Result != storage.CheckFail || *fail.ExitCode != 2 || len([]rune(fail.OutputTail)) != maxCheckTail ||
		strings.Contains(fail.OutputTail, "ZZZZZZZZ") || !strings.HasSuffix(fail.OutputTail, "key [REDACTED]") {
		t.Fatalf("fail = %+v", fail)
	}
	if unknown.Result != storage.CheckUnknown || unknown.ExitCode != nil || unknown.OutputTail != "" {
		t.Fatalf("unknown = %+v", unknown)
	}
	if vet.CheckText != "go vet ./..." || vet.Kind != "lint" {
		t.Fatalf("vet = %+v", vet)
	}
	evs := eventsOf(t, bus, event.CheckRecorded, "c")
	if len(evs) != 5 {
		t.Fatalf("events = %d", len(evs))
	}
	if evs[1].Message != "T c: go build ./... failed (exit 2)" || evs[1].Severity != event.SevInfo {
		t.Fatalf("event = %+v", evs[1])
	}
	for _, e := range evs {
		if strings.Contains(e.Message+e.Payload, "s3cr3t") || strings.Contains(e.Payload, "ZZZZ") {
			t.Fatalf("secret in event: %+v", e)
		}
	}
	var p map[string]any
	json.Unmarshal([]byte(evs[0].Payload), &p)
	if p["kind"] != "test" || p["check"] != "go test ./..." || p["result"] != "pass" || p["session_id"] != "s-c" {
		t.Fatalf("payload = %v", p)
	}
	var n int64
	m.db.Model(&storage.Notification{}).Where("type = ?", event.CheckRecorded).Count(&n)
	if n != 0 {
		t.Fatal("check.recorded must not create an Inbox notification")
	}
	_ = inbox
}

func TestPostToolUseFailureStatus(t *testing.T) {
	m, _, _, _ := newCheckManager(t, "claude")
	m.db.Model(&storage.Task{}).Where("id = ?", "c").Update("status", storage.StatusWaitingForInput)
	hook(t, m, "claude", "PostToolUseFailure", bashFail("f1", "go build ./...", "Exit code 1\nx"))
	if got, _ := m.Get("c"); got.Status != storage.StatusRunning {
		t.Fatalf("after a failed command: %s, want RUNNING", got.Status)
	}
	p := bash("f2", "go test ./...")
	p["error"], p["is_interrupt"] = "Interrupted by user", true
	hook(t, m, "claude", "PostToolUseFailure", p)
	if got, _ := m.Get("c"); got.Status != storage.StatusWaitingForInput {
		t.Fatalf("after an interrupt: %s, want WAITING_FOR_INPUT", got.Status)
	}
	rows := checkRows(t, m)
	if len(rows) != 2 || rows[1].Result != storage.CheckInterrupted || rows[1].ExitCode != nil || rows[1].OutputTail != "Interrupted by user" {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestPostToolUseFailureClosesApprovalAnsweredInTerminal(t *testing.T) {
	m, _, _, _ := newCheckManager(t, "claude")
	call := map[string]any{"tool_name": "Bash", "tool_input": map[string]any{"command": "go test ./..."}}
	aid, out := permission(t, context.Background(), m, "c", call)
	p := bashFail("a1", "go test ./...", "Exit code 1\nFAIL")
	hook(t, m, "claude", "PostToolUseFailure", p)
	if r := result(t, out); r.err != nil || r.d.Decision != "" {
		t.Fatalf("hook answer = %+v %v", r.d, r.err)
	}
	if s := approvalStatus(t, m, aid); s != storage.ApprovalAnswered {
		t.Fatalf("approval status = %s", s)
	}
}

func TestRecordCommandRunsRules(t *testing.T) {
	m, bus, _, repo := newCheckManager(t, "claude")
	tk, _ := m.Get("c")
	now := time.Now().UTC()
	zero := 0
	m.recordCommandRuns(tk, []agent.CommandRun{
		{Ref: "future", Raw: "go test ./a", ExitCode: &zero, FinishedAt: now.Add(time.Hour), MatchesHook: true},
		{Ref: "old", Raw: "go test ./b", ExitCode: &zero, FinishedAt: now.Add(-time.Minute), MatchesHook: true},
		{Ref: "nomatch", Raw: "go test ./c", ExitCode: &zero, FinishedAt: now},
		{Ref: "outside", Raw: "go test ./d", ExitCode: &zero, FinishedAt: now, Cwd: t.TempDir()},
		{Ref: "inside", Raw: "go test ./e", ExitCode: &zero, FinishedAt: now, Cwd: filepath.Join(repo, ".")},
	})
	rows := map[string]storage.CheckRun{}
	for _, r := range checkRows(t, m) {
		rows[r.Ref] = r
	}
	if len(rows) != 4 || rows["outside"].ID != "" {
		t.Fatalf("rows = %+v", rows)
	}
	if f := rows["future"]; f.ObservedAt.After(time.Now()) {
		t.Fatalf("future observed_at not clamped: %+v", f)
	}
	// Only a run that just finished matches the work tree; a forged future time does not.
	for _, ref := range []string{"future", "old", "nomatch", "inside"} {
		if r := rows[ref]; r.Fingerprint != "" || r.RecordedHead != "" {
			t.Fatalf("%s must have no fingerprint: %+v", ref, r)
		}
	}
	// At most maxCheckRows rows per task, newest kept.
	var many []agent.CommandRun
	for i := range maxCheckRows + 5 {
		many = append(many, agent.CommandRun{Ref: fmt.Sprintf("r%d", i), Raw: "go test ./...", ExitCode: &zero, FinishedAt: now})
	}
	m.recordCommandRuns(tk, many)
	var count int64
	m.db.Model(&storage.CheckRun{}).Where("task_id = ?", "c").Count(&count)
	if count != maxCheckRows {
		t.Fatalf("rows kept = %d", count)
	}
	if n := len(eventsOf(t, bus, event.CheckRecorded, "c")); n != 4+maxCheckRows+5 {
		t.Fatalf("events = %d, want one per insert", n)
	}
}

func TestChecksListStaleAndGrouping(t *testing.T) {
	m, _, _, repo := newCheckManager(t, "claude")
	hook(t, m, "claude", "PostToolUse", bash("t1", "go test ./..."))
	hook(t, m, "claude", "PostToolUseFailure", bashFail("t2", "go build ./...", "Exit code 1\nundefined: foo"))
	list, err := m.Checks("c")
	if err != nil || list.SessionID != "s-c" || list.SessionLive || len(list.Checks) != 2 {
		t.Fatalf("list = %+v err = %v", list, err)
	}
	for _, c := range list.Checks {
		if c.Stale == nil || *c.Stale {
			t.Fatalf("right after recording: %+v", c)
		}
	}
	if list.Checks[0].CheckText != "go build ./..." || list.Checks[0].OutputTail == "" || list.Checks[1].OutputTail != "" {
		t.Fatalf("order or tails: %+v", list.Checks)
	}
	os.WriteFile(filepath.Join(repo, "a.txt"), []byte("edited\n"), 0o600)
	list, _ = m.Checks("c")
	if s := list.Checks[0].Stale; s == nil || !*s {
		t.Fatalf("after an edit: %+v", list.Checks[0])
	}
	// Re-run on the edited state, then commit the same content: not stale.
	hook(t, m, "claude", "PostToolUse", bash("t3", "go test ./..."))
	gitT(t, repo, "add", "-A")
	gitT(t, repo, "commit", "-q", "-m", "x")
	list, _ = m.Checks("c")
	if c := list.Checks[0]; c.CheckText != "go test ./..." || c.Stale == nil || *c.Stale {
		t.Fatalf("after git add + commit of the same content: %+v", c)
	}

	// A forged future observed_at does not change the ranking; at most maxCheckList checks.
	tk, _ := m.Get("c")
	zero := 0
	for i := range 7 {
		m.recordCommandRuns(tk, []agent.CommandRun{{Ref: fmt.Sprintf("g%d", i), Raw: fmt.Sprintf("go test ./p%d", i), ExitCode: &zero}})
	}
	m.db.Model(&storage.CheckRun{}).Where("ref = ?", "g0").Update("observed_at", time.Now().Add(240*time.Hour))
	list, _ = m.Checks("c")
	if len(list.Checks) != maxCheckList || list.Checks[0].CheckText != "go test ./p6" {
		t.Fatalf("grouping = %+v", list.Checks)
	}
	for _, c := range list.Checks {
		if c.Stale != nil {
			t.Fatalf("a row without fingerprint must be stale=null: %+v", c)
		}
	}

	// The work tree is gone: still listed, stale unknown.
	hook(t, m, "claude", "PostToolUse", bash("t9", "go vet ./..."))
	os.RemoveAll(repo)
	list, err = m.Checks("c")
	if err != nil || len(list.Checks) == 0 || list.Checks[0].Stale != nil {
		t.Fatalf("gone work tree: %+v %v", list, err)
	}
	if _, err := m.Checks("missing"); err == nil {
		t.Fatal("unknown task must fail")
	}
}

func TestCodexRolloutRecordedOnStop(t *testing.T) {
	m, _, _, repo := newCheckManager(t, "codex")
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := filepath.Join(home, "sessions", "2026", "12", "07")
	os.MkdirAll(dir, 0o755)
	path := filepath.Join(dir, "rollout-2026-12-07T10-00-00-x.jsonl")
	line := func(id, script, cwd string, exit int, status string) string {
		return fmt.Sprintf(`{"type":"event_msg","payload":{"type":"item_completed","item":{"type":"CommandExecution","id":%q,`+
			`"command":["/bin/zsh","-lc",%q],"cwd":%q,"status":%q,"aggregated_output":"boom","exit_code":%d,"duration":{"secs":1,"nanos":0}},`+
			`"completed_at_ms":%d}}`, id, script, "file://"+strings.ReplaceAll(cwd, " ", "%20"), status, exit, time.Now().UnixMilli())
	}
	body := line("exec-1", "go test ./...", repo, 0, "completed") + "\n" +
		line("exec-2", "go build ./...", repo, 1, "failed") + "\n" +
		line("exec-3", "go test ./...", t.TempDir(), 0, "completed") + "\n"
	os.WriteFile(path, []byte(body), 0o644)
	hook(t, m, "codex", "Stop", map[string]any{"transcript_path": path})
	hook(t, m, "codex", "Stop", map[string]any{"transcript_path": path}) // nothing new
	delete(m.rolloutOffsets, "c|"+path)                                  // as after a hostd restart
	hook(t, m, "codex", "PostToolUse", map[string]any{"transcript_path": path, "tool_name": "exec"})
	rows := checkRows(t, m)
	if len(rows) != 2 || rows[0].Result != storage.CheckPass || rows[1].Result != storage.CheckFail || rows[1].OutputTail != "boom" {
		t.Fatalf("rows = %+v", rows)
	}
	list, _ := m.Checks("c")
	for _, c := range list.Checks {
		if c.Stale != nil {
			t.Fatalf("codex rows have no fingerprint: %+v", c)
		}
	}
}
