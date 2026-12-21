package codex

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
)

// Rollout read limits: one call reads at most maxRolloutRead bytes; a line longer than
// maxRolloutLine is skipped (Codex stores whole command outputs inline).
const (
	maxRolloutRead = 4 << 20
	maxRolloutLine = 1 << 20
)

// TranscriptCommandRuns reads the shell commands Codex finished from its rollout file
// (the hook payload's transcript_path), starting at offset from; -1 means the offset is
// unknown (new file or a hostd restart), so only the last maxRolloutRead bytes are read.
//
// The rollout is Codex's internal format (verified with codex-cli 0.174.0): an
// `event_msg` line whose payload is `item_completed` with an item of type
// `CommandExecution`. No item can be matched to the hook that triggered the read, so no
// run has MatchesHook set.
func (p *Provider) TranscriptCommandRuns(path string, from int64) ([]agent.CommandRun, int64, error) {
	var runs []agent.CommandRun
	next, err := scanRollout(path, from, func(line []byte) {
		if !bytes.Contains(line, []byte(`"CommandExecution"`)) {
			return
		}
		if r, ok := rolloutRun(line); ok {
			runs = append(runs, r)
		}
	})
	if err != nil {
		return nil, from, err
	}
	return runs, next, nil
}

// scanRollout calls fn with every whole line of at most maxRolloutLine bytes read from
// offset from (-1: unknown, read only the file's last maxRolloutRead bytes) and returns the
// offset to continue from. The path goes through openRollout's guard.
func scanRollout(path string, from int64, fn func(line []byte)) (int64, error) {
	f, err := openRollout(path)
	if err != nil {
		return from, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return from, err
	}
	size := st.Size()
	start, align := from, false
	switch {
	case from < 0:
		start, align = max(0, size-maxRolloutRead), size > maxRolloutRead
	case from > size: // the file was replaced or truncated
		start = 0
	}
	buf := make([]byte, min(maxRolloutRead, size-start))
	n, err := f.ReadAt(buf, start)
	if err != nil && !errors.Is(err, io.EOF) {
		return from, err
	}
	buf = buf[:n]
	pos := 0
	if align { // started mid-file: skip to the next whole line
		i := bytes.IndexByte(buf, '\n')
		if i < 0 {
			return start + int64(len(buf)), nil
		}
		pos = i + 1
	}
	for {
		i := bytes.IndexByte(buf[pos:], '\n')
		if i < 0 {
			if len(buf)-pos > maxRolloutLine {
				pos = len(buf) // an oversized line without its end yet: skip it; its tail fails to parse
			}
			break // otherwise a partial last line: read it next time
		}
		line := buf[pos : pos+i]
		pos += i + 1
		if len(line) <= maxRolloutLine {
			fn(line)
		}
	}
	return start + int64(pos), nil
}

type rolloutLine struct {
	Type    string `json:"type"`
	Payload struct {
		Type          string `json:"type"`
		CompletedAtMs int64  `json:"completed_at_ms"`
		Item          struct {
			Type             string          `json:"type"`
			ID               string          `json:"id"`
			Command          json.RawMessage `json:"command"`
			Cwd              string          `json:"cwd"`
			Status           string          `json:"status"`
			ExitCode         *int            `json:"exit_code"`
			AggregatedOutput string          `json:"aggregated_output"`
			Duration         struct {
				Secs  int64 `json:"secs"`
				Nanos int64 `json:"nanos"`
			} `json:"duration"`
		} `json:"item"`
	} `json:"payload"`
}

// rolloutRun turns one rollout line into a run: completed or failed with an exit code →
// that code; declined, still running, or no exit code (killed) → no run.
func rolloutRun(line []byte) (agent.CommandRun, bool) {
	var l rolloutLine
	if json.Unmarshal(line, &l) != nil || l.Type != "event_msg" || l.Payload.Type != "item_completed" ||
		l.Payload.Item.Type != "CommandExecution" {
		return agent.CommandRun{}, false
	}
	it := l.Payload.Item
	raw := rawCommand(it.Command)
	if it.ID == "" || raw == "" {
		return agent.CommandRun{}, false
	}
	if (it.Status != "completed" && it.Status != "failed") || it.ExitCode == nil {
		return agent.CommandRun{}, false
	}
	code := *it.ExitCode
	run := agent.CommandRun{Ref: it.ID, Raw: raw, ExitCode: &code, Output: it.AggregatedOutput,
		Duration: time.Duration(it.Duration.Secs)*time.Second + time.Duration(it.Duration.Nanos), Cwd: fileURLPath(it.Cwd)}
	if l.Payload.CompletedAtMs > 0 {
		run.FinishedAt = time.UnixMilli(l.Payload.CompletedAtMs).UTC()
	}
	return run, true
}

// rawCommand returns the shell script of `[shell, -lc|-c, script]`, else the argv joined.
// Codex's parsed_cmd drops pipes, so it is never used.
func rawCommand(msg json.RawMessage) string {
	var argv []string
	if json.Unmarshal(msg, &argv) != nil {
		var s string
		_ = json.Unmarshal(msg, &s)
		return s
	}
	if len(argv) == 3 && (argv[1] == "-lc" || argv[1] == "-c") {
		return argv[2]
	}
	return strings.Join(argv, " ")
}

// fileURLPath turns Codex's file:// cwd (percent-encoded) into a path.
func fileURLPath(s string) string {
	if !strings.HasPrefix(s, "file://") {
		return s
	}
	u, err := url.Parse(s)
	if err != nil {
		return ""
	}
	return u.Path
}

// sessionsRoot is $CODEX_HOME/sessions (default ~/.codex/sessions) with symlinks resolved.
func sessionsRoot() (string, error) {
	home := os.Getenv("CODEX_HOME")
	if home == "" {
		h, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		home = filepath.Join(h, ".codex")
	}
	root, err := filepath.EvalSymlinks(filepath.Join(home, "sessions"))
	if err != nil {
		return "", errors.New("codex sessions directory not found")
	}
	return root, nil
}

// openRollout opens a rollout path from a hook payload only when it is a regular
// rollout-*.jsonl file under $CODEX_HOME/sessions (default ~/.codex/sessions), never
// blocking on a FIFO and never following a final symlink.
func openRollout(path string) (*os.File, error) {
	root, err := sessionsRoot()
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, errors.New("rollout not found")
	}
	name := filepath.Base(real)
	if !strings.HasPrefix(real, root+string(filepath.Separator)) || !strings.HasPrefix(name, "rollout-") ||
		filepath.Ext(name) != ".jsonl" {
		return nil, errors.New("rollout path outside the Codex sessions directory rejected")
	}
	if fi, err := os.Lstat(real); err != nil || !fi.Mode().IsRegular() {
		return nil, errors.New("rollout is not a regular file")
	}
	f, err := os.OpenFile(real, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	if fi, err := f.Stat(); err != nil || !fi.Mode().IsRegular() {
		f.Close()
		return nil, errors.New("rollout is not a regular file")
	}
	return f, nil
}
