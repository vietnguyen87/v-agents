package terminal

import (
	"strings"
	"testing"
)

func TestCleanTerminalLogRemovesAllControlSequences(t *testing.T) {
	raw := "\x1b[?2004h\x1b[>4;0m\x1b[>5u\x1b[?1007$p\x1b[c\x1b]10;?\x1b\\\x1b[?1049h" +
		"\x1b]0;title\x07\x1b]7501;state=done:app=codex\x1b\\\x1bPdcs\x1b\\\x1b(B\x1b=" +
		"\x1b[1;1Hhello\x1b[0m\x07\x08"
	got := CleanTerminalLog(raw, false)
	if got != "hello" {
		t.Fatalf("got %q, want %q", got, "hello")
	}
}

func TestCleanTerminalLogSeparatesCursorPositionedText(t *testing.T) {
	// Codex draws words at absolute positions and parks the cursor elsewhere between frames.
	raw := "\x1b[5;1HRan\x1b[5;5Htouch\x1b[37;3H\x1b[37;3H\x1b[6;1HDo\x1b[2Cnot\x1b[1Grun"
	want := "Ran touch\nDo not run"
	if got := CleanTerminalLog(raw, false); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestCleanTerminalLogKeepsLineBreaksAndOptionalColour(t *testing.T) {
	raw := "\x1b[1mtitle\x1b[22m\r\n\nbody\x1b]8;;https://x\x1b\\link\x1b]8;;\x1b\\\n"
	if got, want := CleanTerminalLog(raw, false), "title\n\nbodylink\n"; got != want {
		t.Fatalf("plain: got %q, want %q", got, want)
	}
	got := CleanTerminalLog(raw, true)
	if !strings.HasPrefix(got, "\x1b[1mtitle\x1b[22m\n\nbody") {
		t.Fatalf("ansi: colour sequences not kept: %q", got)
	}
}

func TestCleanTerminalLogTruncatedSequence(t *testing.T) {
	for _, raw := range []string{"ok\x1b", "ok\x1b[12;", "ok\x1b]0;unterminated", "ok\x1b("} {
		if got := CleanTerminalLog(raw, false); got != "ok" {
			t.Fatalf("%q: got %q", raw, got)
		}
	}
}
