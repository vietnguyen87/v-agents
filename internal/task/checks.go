package task

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"github.com/google/uuid"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/check"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/security"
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
func (h *HookHandler) observeCommands(ctx context.Context, t domain.Task, hookEvent string, p map[string]any) {
	prov, err := h.d.Providers.Get(t.Provider)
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
			if v, ok := h.transcripts.Load(t.ID); ok {
				path = v.(string)
			}
		}
		if path != "" {
			runs = append(runs, h.readTranscriptRuns(t.ID, path, tr)...)
		}
	}
	h.recordCommandRuns(ctx, t, runs)
}

// readTranscriptRuns reads the transcript lines added since the last read for this task.
func (h *HookHandler) readTranscriptRuns(taskID, path string, tr agent.TranscriptCommandReader) []agent.CommandRun {
	h.rolloutMu.Lock()
	defer h.rolloutMu.Unlock()
	if h.rolloutOffsets == nil {
		h.rolloutOffsets = map[string]int64{}
	}
	key := taskID + "|" + path
	from, ok := h.rolloutOffsets[key]
	if !ok {
		from = -1
	}
	runs, next, err := tr.TranscriptCommandRuns(path, from)
	if err != nil {
		h.d.Log.Debug("transcript command read failed", "task", taskID, "err", err)
		return nil
	}
	h.rolloutOffsets[key] = next
	return runs
}

// recordCommandRuns stores the recognised checks, once per provider item, and
// announces each new row with a check.recorded event.
func (h *HookHandler) recordCommandRuns(ctx context.Context, t domain.Task, runs []agent.CommandRun) {
	if len(runs) == 0 {
		return
	}
	// Classify first: most commands are not checks and must not cost a git call in the hook.
	dir, resolved := "", false
	workTree := func() string {
		if !resolved {
			resolved = true
			if tg, err := diffTarget(h.d.Workspace, t); err == nil {
				dir = tg.dir
			}
		}
		return dir
	}
	var rules []check.Rule
	if len(h.opt.RepoChecks) > 0 {
		if name := h.repoNameOf(ctx, t); name != "" {
			rules = h.opt.RepoChecks[name]
		}
	}
	for _, r := range runs {
		mt, ok := check.ClassifyWithRules(r.Raw, rules)
		if !ok {
			continue
		}
		if r.Cwd != "" && !insideDir(workTree(), r.Cwd) {
			continue
		}
		now := h.d.Now()
		row := domain.CheckRun{ID: uuid.NewString(), TaskID: t.ID, Source: domain.CheckSourceAgent, SessionID: t.SessionID, Provider: t.Provider, Ref: r.Ref,
			Kind: mt.Kind, CheckText: mt.Check, Result: domain.CheckUnknown, DurationMs: r.Duration.Milliseconds(),
			ObservedAt: clampTime(r.FinishedAt, t.CreatedAt, now), CreatedAt: now}
		switch {
		case r.Interrupted:
			row.Result = domain.CheckInterrupted
		case mt.Clean && r.ExitCode != nil && !(mt.AfterCd && *r.ExitCode != 0): // a failed cd is not a failed check
			code := *r.ExitCode
			row.ExitCode, row.Result = &code, domain.CheckPass
			if code != 0 {
				row.Result = domain.CheckFail
			}
		}
		if row.Result == domain.CheckFail || row.Result == domain.CheckInterrupted {
			row.OutputTail = lastRunes(security.Redact(r.Output), maxCheckTail)
		}
		if age := now.Sub(r.FinishedAt); r.MatchesHook && age >= 0 && age <= hookMatchWindow && workTree() != "" {
			row.RecordedHead, row.Fingerprint = fingerprintNow(h.d.Workspace, dir)
		}
		if _, err := h.storeCheck(ctx, t.Title, t.Provider, row); err != nil {
			h.d.Log.Warn("check run not stored", "task", t.ID, "err", err)
		}
	}
}

// storeCheck stores row unless a run with the same ref is stored already (an agent run read
// again from a transcript), keeps the task's newest maxCheckRows, and announces a new row
// with a check.recorded event from source. It reports whether row was new.
func (sh *shared) storeCheck(ctx context.Context, title, source string, row domain.CheckRun) (bool, error) {
	stored, err := sh.d.Checks.InsertNew(ctx, row)
	if err != nil || !stored {
		return false, err
	}
	if err := sh.d.Checks.KeepNewest(ctx, row.TaskID, maxCheckRows); err != nil {
		sh.d.Log.Warn("old check runs not pruned", "task", row.TaskID, "err", err)
	}
	msg := title + ": " + describeCheck(row)
	if row.Source == domain.CheckSourceHostd {
		msg = title + ": verify " + describeCheck(row)
	}
	sh.d.Events.Publish(ctx, event.Draft{Type: event.CheckRecorded, Source: source, Severity: event.SevInfo, TaskID: row.TaskID,
		SessionID: row.SessionID, Message: msg,
		Payload: map[string]any{"kind": row.Kind, "check": row.CheckText, "result": row.Result, "session_id": row.SessionID, "source": row.Source}})
	return true, nil
}

// fingerprintNow returns the work tree's head and fingerprint, or two empty strings when
// they cannot be taken within the budget.
func fingerprintNow(ws interface {
	GitFacts
	Diffs
}, dir string) (string, string) {
	ctx, cancel := context.WithTimeout(context.Background(), fingerprintBudget)
	defer cancel()
	var head string
	fp, ok := bounded(ctx, func() (string, error) {
		head = ws.HeadOrEmptyTree(dir)
		return ws.Fingerprint(ctx, dir, head)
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

func describeCheck(r domain.CheckRun) string {
	switch r.Result {
	case domain.CheckPass:
		return r.CheckText + " passed"
	case domain.CheckFail:
		return fmt.Sprintf("%s failed (exit %d)", r.CheckText, *r.ExitCode)
	case domain.CheckInterrupted:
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
	domain.CheckRun
	Stale *bool
}

// CheckList is the task's latest checks, whether its agent session is still live, and its
// repository's verify command (nil: none).
type CheckList struct {
	SessionID   string
	SessionLive bool
	Checks      []CheckResult
	Verify      *VerifyStatus
}

// Checks returns the newest recorded run of each distinct check (by hostd's record time,
// at most maxCheckList), each with a stale flag computed against the current work tree.
// A hostd run and an agent run of the same command are distinct checks.
// It works when the work tree is gone; then every stale flag is nil.
func (lc *Lifecycle) Checks(ctx context.Context, id string) (CheckList, error) {
	t, err := lc.Get(ctx, id)
	if err != nil {
		return CheckList{}, err
	}
	rows, err := lc.d.Checks.Recent(ctx, id, maxCheckRows)
	if err != nil {
		return CheckList{}, err
	}
	out := CheckList{SessionID: t.SessionID, Checks: []CheckResult{}, Verify: lc.verifyStatus(ctx, t)}
	if t.SessionID != "" {
		if s, err := lc.LiveSession(ctx, t.SessionID); err == nil {
			out.SessionLive = s.Alive
		}
	}
	seen := map[string]bool{}
	for _, r := range rows {
		key := r.Source + "\x00" + r.Kind + "\x00" + r.CheckText
		if seen[key] || len(out.Checks) == maxCheckList {
			continue
		}
		seen[key] = true
		out.Checks = append(out.Checks, CheckResult{CheckRun: r})
	}
	tg, err := diffTarget(lc.d.Workspace, t)
	if err != nil {
		return out, nil
	}
	current := map[string]*string{}                            // recorded head -> fingerprint now (nil: unknown)
	ctx, cancel := context.WithTimeout(ctx, fingerprintBudget) // one budget for all heads
	defer cancel()
	for i := range out.Checks {
		c := &out.Checks[i]
		if c.Fingerprint == "" || c.RecordedHead == "" {
			continue
		}
		fp, done := current[c.RecordedHead]
		if !done {
			head := c.RecordedHead
			if v, ok := bounded(ctx, func() (string, error) { return lc.d.Workspace.Fingerprint(ctx, tg.dir, head) }); ok {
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
