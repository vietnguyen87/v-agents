package hookclient

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os/exec"
	"strconv"
	"sync"
	"syscall"
	"time"
)

// Claude Code's status line input carries the account's plan limits (verified with Claude
// Code 2.1.334; not in its public settings docs, so read defensively):
//
//	"rate_limits": {"five_hour": {"used_percentage": 9, "resets_at": 1797762600},
//	                "seven_day": {"used_percentage": 11, "resets_at": 1798074000}}
//
// null until the first API reply of a session. resets_at is Unix seconds.
type statusLineInput struct {
	RateLimits *struct {
		FiveHour *limitWindow `json:"five_hour"`
		SevenDay *limitWindow `json:"seven_day"`
	} `json:"rate_limits"`
}

type limitWindow struct {
	UsedPercentage json.Number `json:"used_percentage"`
	ResetsAt       json.Number `json:"resets_at"`
}

// usable reports whether a window has a percentage and a reset time.
func (w *limitWindow) usable() bool {
	if w == nil {
		return false
	}
	_, perr := strconv.ParseFloat(string(w.UsedPercentage), 64)
	r, rerr := strconv.ParseInt(string(w.ResetsAt), 10, 64)
	return perr == nil && rerr == nil && r > 0
}

// LimitsPayload trims a Claude status line input to its two plan-limit windows, numbers
// only; nil when it holds no usable window. Nothing else of the input (paths, model, cost)
// is kept.
func LimitsPayload(in []byte) []byte {
	var s statusLineInput
	if json.Unmarshal(in, &s) != nil || s.RateLimits == nil {
		return nil
	}
	out := struct {
		FiveHour *limitWindow `json:"five_hour,omitempty"`
		SevenDay *limitWindow `json:"seven_day,omitempty"`
	}{}
	if w := s.RateLimits.FiveHour; w.usable() {
		out.FiveHour = w
	}
	if w := s.RateLimits.SevenDay; w.usable() {
		out.SevenDay = w
	}
	if out.FiveHour == nil && out.SevenDay == nil {
		return nil
	}
	b, _ := json.Marshal(out)
	return b
}

// StatusLineTimes bounds the status line: how long the post to the daemon may take, and how
// long the owner's command may run.
type StatusLineTimes struct {
	Post time.Duration
	Run  time.Duration
}

// DefaultStatusLineTimes are the bounds `hostd statusline` uses.
var DefaultStatusLineTimes = StatusLineTimes{Post: 500 * time.Millisecond, Run: 2 * time.Second}

// StatusLine is `hostd statusline`: it sends the input's plan limits to the daemon as a
// Claude StatusLine event and, at the same time, runs the owner's own status line command
// (run, through /bin/sh) on the same input, copying its output to out. Outside a hostd task
// (c nil) the limits go to limitsFile instead (WriteLimitsFile; "" writes nothing), which the
// daemon reads every minute. The command's output is printed only when it finishes in time;
// errors of every part are silent, so the status line never shows a hostd error.
func StatusLine(in []byte, c *Client, limitsFile, run string, out io.Writer, times StatusLineTimes) {
	var wg sync.WaitGroup
	if payload := LimitsPayload(in); payload != nil && (c != nil || limitsFile != "") {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if c != nil {
				_, _ = c.Send("claude", "StatusLine", payload, times.Post)
			} else {
				_ = WriteLimitsFile(limitsFile, payload, time.Now())
			}
		}()
	}
	if run != "" {
		if b, ok := runOwnerCommand(run, in, times.Run); ok {
			out.Write(b)
		}
	}
	wg.Wait()
}

// runOwnerCommand runs cmd with in on stdin and returns its stdout when it ends within
// timeout. The command runs in its own process group, killed whole at the timeout, so a
// child that keeps the output pipe open cannot hold the status line.
func runOwnerCommand(cmd string, in []byte, timeout time.Duration) ([]byte, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	x := exec.CommandContext(ctx, "/bin/sh", "-c", cmd)
	x.Stdin = bytes.NewReader(in)
	var stdout bytes.Buffer
	x.Stdout = &stdout
	x.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	x.Cancel = func() error { return syscall.Kill(-x.Process.Pid, syscall.SIGKILL) }
	x.WaitDelay = 100 * time.Millisecond
	_ = x.Run() // the owner's exit code is ignored
	if ctx.Err() != nil {
		return nil, false
	}
	return stdout.Bytes(), true
}
