package task

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm/clause"

	"personal-ai-workspace/internal/agent"
	"personal-ai-workspace/internal/check"
	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/workspace"
)

const (
	maxCheckTail      = 2000             // characters of output kept for a failed or interrupted check
	maxCheckRows      = 50               // rows kept per task
	maxCheckList      = 5                // checks returned per task
	fingerprintBudget = 3 * time.Second  // the hook client waits 5 s in all
	hookMatchWindow   = 30 * time.Second // a run older than this no longer matches the work tree
)

// observeCommands records the check runs a hook reports: from the payload itself
// (Claude-style PostToolUse/PostToolUseFailure) or from new lines of the provider's
// transcript (Codex, on PostToolUse and Stop). Errors are logged, never returned.
func (m *Manager) observeCommands(t storage.Task, hookEvent string, p map[string]any) {
	if m.reg == nil {
		return
	}
	prov, err := m.reg.Get(t.Provider)
	if err != nil {
		return
	}
	var runs []agent.CommandRun
	if hr, ok := prov.(agent.HookCommandReader); ok && (hookEvent == "PostToolUse" || hookEvent == "PostToolUseFailure") {
		if r, ok := hr.HookCommandRun(hookEvent, p); ok {
			runs = append(runs, r)
		}
	}
	if tr, ok := prov.(agent.TranscriptCommandReader); ok && (hookEvent == "PostToolUse" || hookEvent == "Stop") {
		path := agent.Str(p, "transcript_path")
		if path == "" {
			if v, ok := m.transcripts.Load(t.ID); ok {
				path = v.(string)
			}
		}
		if path != "" {
			runs = append(runs, m.readTranscriptRuns(t.ID, path, tr)...)
		}
	}
	m.recordCommandRuns(t, runs)
}

// readTranscriptRuns reads the transcript lines added since the last read for this task.
func (m *Manager) readTranscriptRuns(taskID, path string, tr agent.TranscriptCommandReader) []agent.CommandRun {
	m.rolloutMu.Lock()
	defer m.rolloutMu.Unlock()
	if m.rolloutOffsets == nil {
		m.rolloutOffsets = map[string]int64{}
	}
	key := taskID + "|" + path
	from, ok := m.rolloutOffsets[key]
	if !ok {
		from = -1
	}
	runs, next, err := tr.TranscriptCommandRuns(path, from)
	if err != nil {
		m.log.Debug("transcript command read failed", "task", taskID, "err", err)
		return nil
	}
	m.rolloutOffsets[key] = next
	return runs
}

// recordCommandRuns stores the runs that are built-in checks, once per provider item, and
// announces each new row with a check.recorded event.
func (m *Manager) recordCommandRuns(t storage.Task, runs []agent.CommandRun) {
	if len(runs) == 0 {
		return
	}
	// Classify first: most commands are not checks and must not cost a git call in the hook.
	dir, resolved := "", false
	workTree := func() string {
		if !resolved {
			resolved = true
			if tg, err := diffTarget(t); err == nil {
				dir = tg.dir
			}
		}
		return dir
	}
	for _, r := range runs {
		mt, ok := check.Classify(r.Raw)
		if !ok {
			continue
		}
		if r.Cwd != "" && !insideDir(workTree(), r.Cwd) {
			continue
		}
		now := time.Now().UTC()
		row := storage.CheckRun{ID: uuid.NewString(), TaskID: t.ID, SessionID: t.SessionID, Provider: t.Provider, Ref: r.Ref,
			Kind: mt.Kind, CheckText: mt.Check, Result: storage.CheckUnknown, DurationMs: r.Duration.Milliseconds(),
			ObservedAt: clampTime(r.FinishedAt, t.CreatedAt, now), CreatedAt: now}
		switch {
		case r.Interrupted:
			row.Result = storage.CheckInterrupted
		case mt.Clean && r.ExitCode != nil && !(mt.AfterCd && *r.ExitCode != 0): // a failed cd is not a failed check
			code := *r.ExitCode
			row.ExitCode, row.Result = &code, storage.CheckPass
			if code != 0 {
				row.Result = storage.CheckFail
			}
		}
		if row.Result == storage.CheckFail || row.Result == storage.CheckInterrupted {
			row.OutputTail = lastRunes(security.Redact(r.Output), maxCheckTail)
		}
		if age := now.Sub(r.FinishedAt); r.MatchesHook && age >= 0 && age <= hookMatchWindow && workTree() != "" {
			row.RecordedHead, row.Fingerprint = fingerprintNow(dir)
		}
		res := m.db.Clauses(clause.OnConflict{DoNothing: true}).Create(&row)
		if res.Error != nil {
			m.log.Warn("check run not stored", "task", t.ID, "err", res.Error)
			continue
		}
		if res.RowsAffected == 0 {
			continue // already stored from an earlier read
		}
		m.db.Exec(`DELETE FROM check_runs WHERE task_id = ? AND id NOT IN
			(SELECT id FROM check_runs WHERE task_id = ? ORDER BY created_at DESC LIMIT ?)`, t.ID, t.ID, maxCheckRows)
		m.bus.Publish(context.Background(), event.Draft{Type: event.CheckRecorded, Source: t.Provider, Severity: event.SevInfo, TaskID: t.ID,
			SessionID: t.SessionID, Message: t.Title + ": " + describeCheck(row),
			Payload: map[string]any{"kind": row.Kind, "check": row.CheckText, "result": row.Result, "session_id": row.SessionID}})
	}
}

// fingerprintNow returns the work tree's head and fingerprint, or two empty strings when
// they cannot be taken within the budget.
func fingerprintNow(dir string) (string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), fingerprintBudget)
	defer cancel()
	var head string
	fp, ok := bounded(ctx, func() (string, error) {
		head = workspace.HeadOrEmptyTree(dir)
		return workspace.Fingerprint(ctx, dir, head)
	})
	if !ok {
		return "", ""
	}
	return head, fp
}

// bounded runs fn but returns by ctx's deadline at the latest: some git calls inside
// (config, rev-parse) have their own longer timeout, and the hook client waits only 5 s.
// A late fn finishes in the background and its result is dropped.
func bounded(ctx context.Context, fn func() (string, error)) (string, bool) {
	type res struct {
		v   string
		err error
	}
	done := make(chan res, 1)
	go func() { v, err := fn(); done <- res{v, err} }()
	select {
	case r := <-done:
		return r.v, r.err == nil
	case <-ctx.Done():
		return "", false
	}
}

func describeCheck(r storage.CheckRun) string {
	switch r.Result {
	case storage.CheckPass:
		return r.CheckText + " passed"
	case storage.CheckFail:
		return fmt.Sprintf("%s failed (exit %d)", r.CheckText, *r.ExitCode)
	case storage.CheckInterrupted:
		return r.CheckText + " interrupted"
	}
	return r.CheckText + " ran (result unknown)"
}

// insideDir reports whether path is dir or below it, after resolving symbolic links.
func insideDir(dir, path string) bool {
	if dir == "" {
		return false
	}
	if real, err := filepath.EvalSymlinks(path); err == nil {
		path = real
	}
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && (rel == "." || filepath.IsLocal(rel))
}

// clampTime keeps a reported time within [lo, hi]; a zero time becomes hi.
func clampTime(v, lo, hi time.Time) time.Time {
	switch {
	case v.IsZero() || v.After(hi):
		return hi
	case !lo.IsZero() && v.Before(lo):
		return lo.UTC()
	}
	return v.UTC()
}

func lastRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[len(r)-n:])
	}
	return s
}

// CheckResult is a recorded check with whether the code changed since it ran
// (nil: unknown).
type CheckResult struct {
	storage.CheckRun
	Stale *bool `json:"stale"`
}

// CheckList is what GET /tasks/{id}/checks returns.
type CheckList struct {
	SessionID   string        `json:"session_id"`
	SessionLive bool          `json:"session_live"`
	Checks      []CheckResult `json:"checks"`
}

// Checks returns the newest recorded run of each distinct check (by hostd's record time,
// at most maxCheckList), each with a stale flag computed against the current work tree.
// It works when the work tree is gone; then every stale flag is nil.
func (m *Manager) Checks(id string) (CheckList, error) {
	t, err := m.Get(id)
	if err != nil {
		return CheckList{}, err
	}
	var rows []storage.CheckRun
	if err := m.db.Where("task_id = ?", id).Order("created_at DESC").Limit(maxCheckRows).Find(&rows).Error; err != nil {
		return CheckList{}, err
	}
	out := CheckList{SessionID: t.SessionID, Checks: []CheckResult{}}
	if t.SessionID != "" && m.tmux != nil {
		if s, err := m.LiveSession(t.SessionID); err == nil {
			out.SessionLive = s.Alive
		}
	}
	seen := map[string]bool{}
	for _, r := range rows {
		key := r.Kind + "\x00" + r.CheckText
		if seen[key] || len(out.Checks) == maxCheckList {
			continue
		}
		seen[key] = true
		out.Checks = append(out.Checks, CheckResult{CheckRun: r})
	}
	tg, err := diffTarget(t)
	if err != nil {
		return out, nil
	}
	current := map[string]*string{}                                             // recorded head -> fingerprint now (nil: unknown)
	ctx, cancel := context.WithTimeout(context.Background(), fingerprintBudget) // one budget for all heads
	defer cancel()
	for i := range out.Checks {
		c := &out.Checks[i]
		if c.Fingerprint == "" || c.RecordedHead == "" {
			continue
		}
		fp, done := current[c.RecordedHead]
		if !done {
			head := c.RecordedHead
			if v, ok := bounded(ctx, func() (string, error) { return workspace.Fingerprint(ctx, tg.dir, head) }); ok {
				fp = &v
			}
			current[c.RecordedHead] = fp
		}
		if fp != nil {
			stale := *fp != c.Fingerprint
			c.Stale = &stale
		}
	}
	return out, nil
}
