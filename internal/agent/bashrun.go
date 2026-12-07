package agent

import (
	"regexp"
	"strconv"
	"time"
)

// exitCodeRe matches the start of Claude Code's PostToolUseFailure error for a command that
// ran and exited non-zero: "Exit code N", then the output on the next lines.
var exitCodeRe = regexp.MustCompile(`^Exit code (\d+)\n?`)

// BashRunFromHook reads a finished Bash command from a Claude-style hook payload.
//
//   - PostToolUse fires only for a command that exited 0.
//   - PostToolUseFailure carries "Exit code N\n<output>" for a non-zero exit, or is_interrupt.
//
// A denied, blocked or timed-out command has neither, and a run_in_background call has
// no exit status yet: none of them is a run.
func BashRunFromHook(hookEvent string, p map[string]any) (CommandRun, bool) {
	if Str(p, "tool_name") != "Bash" {
		return CommandRun{}, false
	}
	in := Obj(p, "tool_input")
	raw, ref := Str(in, "command"), Str(p, "tool_use_id")
	if raw == "" || ref == "" {
		return CommandRun{}, false
	}
	if bg, _ := in["run_in_background"].(bool); bg {
		return CommandRun{}, false
	}
	run := CommandRun{Ref: ref, Raw: raw, Duration: time.Duration(Num(p, "duration_ms")) * time.Millisecond,
		FinishedAt: time.Now().UTC(), MatchesHook: true}
	switch hookEvent {
	case "PostToolUse":
		if interrupted, _ := Obj(p, "tool_response")["interrupted"].(bool); interrupted {
			return CommandRun{}, false // cut short (e.g. a timeout): the status is not the command's
		}
		zero := 0
		run.ExitCode = &zero
	case "PostToolUseFailure":
		if interrupt, _ := p["is_interrupt"].(bool); interrupt {
			run.Interrupted = true
			run.Output = Str(p, "error")
			return run, true
		}
		msg := Str(p, "error")
		m := exitCodeRe.FindStringSubmatch(msg)
		if m == nil {
			return CommandRun{}, false
		}
		code, err := strconv.Atoi(m[1])
		if err != nil {
			return CommandRun{}, false
		}
		run.ExitCode, run.Output = &code, msg[len(m[0]):]
	default:
		return CommandRun{}, false
	}
	return run, true
}
