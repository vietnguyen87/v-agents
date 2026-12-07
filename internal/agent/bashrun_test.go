package agent

import (
	"encoding/json"
	"testing"
	"time"
)

// Payloads trimmed from Claude Code 2.1.334 probes (see the check-run gate report).
const (
	probePass = `{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"echo hello","description":"Print hello"},
		"tool_response":{"stdout":"hello","stderr":"","interrupted":false,"isImage":false,"noOutputExpected":false},"tool_use_id":"toolu_019t","duration_ms":506}`
	probeFail = `{"hook_event_name":"PostToolUseFailure","tool_name":"Bash","tool_input":{"command":"sh -c 'exit 3'"},
		"tool_use_id":"toolu_014m","error":"Exit code 3\nboom\nmore","is_interrupt":false,"duration_ms":486}`
	probeBackground = `{"hook_event_name":"PostToolUse","tool_name":"Bash","tool_input":{"command":"ping -c 3 127.0.0.1","run_in_background":true},
		"tool_response":{"stdout":"","stderr":"","interrupted":false,"backgroundTaskId":"bhnz"},"tool_use_id":"toolu_bg"}`
)

func payload(t *testing.T, s string) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestBashRunFromHook(t *testing.T) {
	r, ok := BashRunFromHook("PostToolUse", payload(t, probePass))
	if !ok || r.ExitCode == nil || *r.ExitCode != 0 || r.Ref != "toolu_019t" || r.Raw != "echo hello" ||
		r.Duration != 506*time.Millisecond || !r.MatchesHook || r.Interrupted {
		t.Fatalf("pass = %+v ok=%v", r, ok)
	}
	r, ok = BashRunFromHook("PostToolUseFailure", payload(t, probeFail))
	if !ok || r.ExitCode == nil || *r.ExitCode != 3 || r.Output != "boom\nmore" {
		t.Fatalf("fail = %+v ok=%v", r, ok)
	}
	r, ok = BashRunFromHook("PostToolUseFailure", payload(t,
		`{"tool_name":"Bash","tool_input":{"command":"go test ./..."},"tool_use_id":"t1","error":"Interrupted","is_interrupt":true}`))
	if !ok || !r.Interrupted || r.ExitCode != nil {
		t.Fatalf("interrupt = %+v ok=%v", r, ok)
	}
	for name, p := range map[string]string{
		"background": probeBackground,
		"denied/blocked/timeout (no exit code)": `{"tool_name":"Bash","tool_input":{"command":"go test ./..."},"tool_use_id":"t2",
			"error":"Command timed out after 2m","is_interrupt":false}`,
		"other tool":     `{"tool_name":"Edit","tool_input":{"file_path":"a"},"tool_use_id":"t3"}`,
		"no tool_use_id": `{"tool_name":"Bash","tool_input":{"command":"go test ./..."}}`,
		"interrupted PostToolUse": `{"tool_name":"Bash","tool_input":{"command":"go test ./..."},"tool_use_id":"t4",
			"tool_response":{"interrupted":true}}`,
	} {
		ev := "PostToolUseFailure"
		if name == "background" || name == "other tool" || name == "interrupted PostToolUse" {
			ev = "PostToolUse"
		}
		if r, ok := BashRunFromHook(ev, payload(t, p)); ok {
			t.Errorf("%s: got a run %+v", name, r)
		}
	}
	if _, ok := BashRunFromHook("Stop", payload(t, probePass)); ok {
		t.Error("Stop is not a command run")
	}
}
