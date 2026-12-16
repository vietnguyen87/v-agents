package codex

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
)

// TestHookArgvGolden pins the exact hook argv: Codex asks "Hooks need review" again
// whenever any rendered hook changes, so this literal must only change on purpose.
func TestHookArgvGolden(t *testing.T) {
	p := &Provider{Path: "codex"}
	l, err := p.Launch(agent.LaunchRequest{Mode: agent.ModeInteractive, ApprovalTimeout: 5 * time.Minute,
		HookCommand: func(ev string) string { return "'/opt/hostd' hook --provider codex --event " + ev }})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"codex",
		"-c",
		"hooks.SessionStart=[{hooks=[{type=\"command\",command=\"'/opt/hostd' hook --provider codex --event SessionStart\",timeout=10}]}]",
		"-c",
		"hooks.UserPromptSubmit=[{hooks=[{type=\"command\",command=\"'/opt/hostd' hook --provider codex --event UserPromptSubmit\",timeout=10}]}]",
		"-c",
		"hooks.PostToolUse=[{hooks=[{type=\"command\",command=\"'/opt/hostd' hook --provider codex --event PostToolUse\",timeout=10}]}]",
		"-c",
		"hooks.PermissionRequest=[{matcher=\"*\",hooks=[{type=\"command\",command=\"'/opt/hostd' hook --provider codex --event PermissionRequest\",timeout=315}]}]",
		"-c",
		"hooks.Stop=[{hooks=[{type=\"command\",command=\"'/opt/hostd' hook --provider codex --event Stop\",timeout=10}]}]",
		"-c",
		"hooks.SessionEnd=[{hooks=[{type=\"command\",command=\"'/opt/hostd' hook --provider codex --event SessionEnd\",timeout=3}]}]",
		"--no-alt-screen",
	}
	if !slices.Equal(l.Argv, want) {
		t.Fatalf("hook argv changed (Codex would ask for hook trust again):\n got  %q\n want %q", l.Argv, want)
	}
}

// item renders a rollout item_completed line like codex-cli 0.174.0 writes.
func item(id, script, status string, exit any, cwd string) string {
	ec := "null"
	if exit != nil {
		ec = fmt.Sprint(exit)
	}
	return fmt.Sprintf(`{"timestamp":"2026-12-07T09:40:12Z","type":"event_msg","payload":{"type":"item_completed","thread_id":"th","turn_id":"tu",`+
		`"item":{"type":"CommandExecution","id":%q,"command":["/bin/zsh","-lc",%q],"cwd":%q,"process_id":"1","source":"unified_exec_startup",`+
		`"status":%q,"aggregated_output":"out of %s","exit_code":%s,"duration":{"secs":2,"nanos":500000000},"parsed_cmd":[]},`+
		`"started_at_ms":1796634660000,"completed_at_ms":1796634666674}}`, id, script, cwd, status, id, ec)
}

func sessionsDir(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	dir := filepath.Join(home, "sessions", "2026", "12", "07")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestTranscriptCommandRuns(t *testing.T) {
	dir := sessionsDir(t)
	path := filepath.Join(dir, "rollout-2026-12-07T10-40-48-abc.jsonl")
	lines := []string{
		`{"type":"session_meta","payload":{"originator":"codex-tui"}}`,
		item("exec-1", "cd /w && go test ./... 2>&1 | tail -3", "completed", 0, "file:///Users/me/Craft%20Anything/app"),
		item("exec-2", "go build ./...", "failed", 2, "file:///w"),
		item("exec-3", "go test ./...", "declined", nil, "file:///w"),
		item("exec-4", "go vet ./...", "failed", nil, "file:///w"),
		item("exec-6", "go vet ./...", "completed", nil, "file:///w"), // killed: no exit code
		`{"type":"response_item","payload":{"type":"custom_tool_call","name":"exec","call_id":"call_1"}}`,
	}
	partial := item("exec-5", "go test ./...", "completed", 0, "file:///w")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"+partial[:40]), 0o644); err != nil {
		t.Fatal(err)
	}
	p := &Provider{}
	runs, off, err := p.TranscriptCommandRuns(path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 2 {
		t.Fatalf("runs = %+v", runs)
	}
	r := runs[0]
	if r.Ref != "exec-1" || r.Raw != "cd /w && go test ./... 2>&1 | tail -3" || *r.ExitCode != 0 ||
		r.Cwd != "/Users/me/Craft Anything/app" || r.Duration != 2500*time.Millisecond || r.MatchesHook ||
		!r.FinishedAt.Equal(time.UnixMilli(1796634666674)) {
		t.Fatalf("run 0 = %+v", r)
	}
	if runs[1].Ref != "exec-2" || *runs[1].ExitCode != 2 || runs[1].Output != "out of exec-2" {
		t.Fatalf("run 1 = %+v", runs[1])
	}
	// The partial last line is read once it is complete; nothing earlier is read again.
	f, _ := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(partial[40:] + "\n")
	f.Close()
	runs, off2, err := p.TranscriptCommandRuns(path, off)
	if err != nil || len(runs) != 1 || runs[0].Ref != "exec-5" {
		t.Fatalf("resume: runs = %+v err = %v", runs, err)
	}
	// A file shorter than the offset was replaced: read from the start.
	os.WriteFile(path, []byte(item("exec-9", "go test ./...", "completed", 0, "file:///w")+"\n"), 0o644)
	if runs, _, _ := p.TranscriptCommandRuns(path, off2); len(runs) != 1 || runs[0].Ref != "exec-9" {
		t.Fatalf("shrink: runs = %+v", runs)
	}
}

func TestTranscriptCommandRunsSkipsOversizedLineAndStartsAtTail(t *testing.T) {
	dir := sessionsDir(t)
	path := filepath.Join(dir, "rollout-big.jsonl")
	huge := item("exec-big", "go test ./...", "completed", 0, "file:///w")
	huge = strings.Replace(huge, `"aggregated_output":"`, `"aggregated_output":"`+strings.Repeat("x", maxRolloutLine), 1)
	body := huge + "\n" + item("exec-ok", "go test ./...", "completed", 0, "file:///w") + "\n"
	os.WriteFile(path, []byte(body), 0o644)
	p := &Provider{}
	runs, off, err := p.TranscriptCommandRuns(path, 0)
	if err != nil || len(runs) != 1 || runs[0].Ref != "exec-ok" || off != int64(len(body)) {
		t.Fatalf("runs = %+v off = %d err = %v", runs, off, err)
	}
	// Unknown offset (hostd restart) on a file over the read cap: only whole lines of the tail.
	pad := strings.Repeat(`{"type":"noise","payload":{}}`+"\n", maxRolloutRead/30+10)
	os.WriteFile(path, []byte(item("exec-old", "go test ./...", "completed", 0, "file:///w")+"\n"+pad+
		item("exec-new", "go test ./...", "completed", 0, "file:///w")+"\n"), 0o644)
	runs, _, err = p.TranscriptCommandRuns(path, -1)
	if err != nil || len(runs) != 1 || runs[0].Ref != "exec-new" {
		t.Fatalf("tail start: runs = %+v err = %v", runs, err)
	}
}

func TestOpenRolloutRejectsUnsafePaths(t *testing.T) {
	dir := sessionsDir(t)
	outside := filepath.Join(t.TempDir(), "rollout-x.jsonl")
	os.WriteFile(outside, []byte("{}\n"), 0o644)
	link := filepath.Join(dir, "rollout-link.jsonl")
	os.Symlink(outside, link)
	wrongName := filepath.Join(dir, "notes.jsonl")
	os.WriteFile(wrongName, []byte("{}\n"), 0o644)
	fifo := filepath.Join(dir, "rollout-fifo.jsonl")
	if err := syscall.Mkfifo(fifo, 0o644); err != nil {
		t.Fatal(err)
	}
	p := &Provider{}
	for name, path := range map[string]string{"outside": outside, "symlink out of the root": link, "wrong name": wrongName, "fifo": fifo} {
		done := make(chan error, 1)
		go func() { _, _, err := p.TranscriptCommandRuns(path, 0); done <- err }()
		select {
		case err := <-done:
			if err == nil {
				t.Errorf("%s: accepted", name)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s: blocked", name)
		}
	}
}
