package task

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

// maxWarningLines caps the "path — reason" lines a worktree warning carries.
const maxWarningLines = 50

// warningDetail joins at most maxWarningLines lines, redacted: paths and reasons can carry
// a secret-shaped name.
func warningDetail(lines []string) string {
	if len(lines) > maxWarningLines {
		more := len(lines) - maxWarningLines
		lines = append(lines[:maxWarningLines:maxWarningLines], fmt.Sprintf("… %d more", more))
	}
	return security.Redact(strings.Join(lines, "\n"))
}

// prepareWorktree copies the main checkout's .worktreeinclude files into a new (or
// recreated) worktree. Problems never stop the launch: they become one worktree.warning.
func (lc *Lifecycle) prepareWorktree(ctx context.Context, t domain.Task) {
	res, err := lc.d.Workspace.CopyIncluded(t.RepoPath, t.WorktreePath)
	lines := res.Lines()
	if err != nil {
		lines = append([]string{workspace.IncludeFile + " — " + err.Error()}, lines...)
	}
	if res.Copied > 0 || len(res.Skipped) > 0 || len(lines) > 0 {
		lc.d.Audit.Record(ctx, "task-manager", "worktree.include", t.ID, fmt.Sprintf("copied=%d bytes=%d skipped=%d",
			res.Copied, res.Bytes, len(res.Skipped)+len(res.Unsupported)))
	}
	if len(lines) == 0 {
		return
	}
	lc.d.Events.Publish(ctx, event.Draft{Type: event.WorktreeWarning, Source: "task-manager", Severity: event.SevWarning, TaskID: t.ID,
		Message: t.Title + ": some local files were not copied into the worktree",
		Payload: map[string]any{"kind": "include_copy", "detail": warningDetail(lines)}})
}

// startPoint picks the commit a new worktree starts at: the task's base_ref, else its
// repository's configured base_ref, else the configured default. A remote-tracking ref is
// fetched first; a failed fetch falls back to the local ref with a "base_fetch" warning. A
// missing configured ref falls back to HEAD ("") with a "base_ref_missing" warning; a
// missing ref the user chose fails the launch.
// Callers hold lc.mu: the fetch is bounded by workspace's fetch timeout.
func (lc *Lifecycle) startPoint(ctx context.Context, t domain.Task) (commit string, warning *event.Draft, err error) {
	ws := lc.d.Workspace
	ref, chosen := t.BaseRef, t.BaseRef != ""
	if !chosen {
		ref = lc.opt.DefaultBaseRef
		if len(lc.opt.RepoBaseRef) > 0 {
			ref = lc.DefaultBaseRef(lc.repoNameOf(ctx, t))
		}
	}
	if ref == "" {
		return "", nil, nil
	}
	var fetchErr error
	resolve, remote, branch, err := ws.StartRef(t.RepoPath, ref)
	if err == nil && remote != "" {
		fetchErr = ws.FetchRef(t.RepoPath, remote, branch)
		lc.d.Audit.Record(ctx, "task-manager", "worktree.fetch", t.ID, fmt.Sprintf("ref=%s ok=%t", ref, fetchErr == nil))
	}
	if err == nil {
		commit, err = ws.ResolveStart(t.RepoPath, resolve)
	}
	warn := func(kind, msg string, lines ...string) *event.Draft {
		if fetchErr != nil {
			lines = append([]string{"Fetch failed: " + fetchErr.Error()}, lines...)
		}
		return &event.Draft{Type: event.WorktreeWarning, Source: "task-manager", Severity: event.SevWarning, TaskID: t.ID,
			Message: t.Title + ": " + msg, Payload: map[string]any{"kind": kind, "detail": warningDetail(lines)}}
	}
	switch {
	case err != nil && chosen:
		if fetchErr != nil {
			// The reason is stored and published: git's message may carry a credential-shaped URL.
			return "", nil, fmt.Errorf("start point: %w (fetch failed: %s)", err, security.Redact(fetchErr.Error()))
		}
		return "", nil, fmt.Errorf("start point: %w", err)
	case err != nil:
		return "", warn("base_ref_missing", ref+" was not found; the worktree started from the main checkout",
			err.Error(), "Started from the main checkout's HEAD instead ("+ws.CurrentBranch(t.RepoPath)+")."), nil
	case fetchErr != nil:
		used := "Started from " + shortCommit(commit) + ", the local " + ref
		if when := ws.RefUpdated(t.RepoPath, resolve); when != "" {
			used += " (" + when + ")"
		}
		return commit, warn("base_fetch", "could not fetch "+ref+"; started from the local copy", used+"."), nil
	}
	return commit, nil, nil
}

func shortCommit(c string) string {
	if len(c) > 10 {
		return c[:10]
	}
	return c
}

// ErrWorktreeBusy means another archive, removal or launch is changing the task's worktree.
var ErrWorktreeBusy = fmt.Errorf("%w: the task's worktree is being changed; try again in a moment", ErrInvalidState)

// PreviewError is a refused worktree removal, with the preview as it is now so the user can
// decide again. It wraps workspace.ErrPreviewChanged or workspace.ErrRemovalBlocked.
type PreviewError struct {
	Err     error
	Preview workspace.Preview
}

func (e *PreviewError) Error() string { return e.Err.Error() }

func (e *PreviewError) Unwrap() error { return e.Err }

// ArchiveOptions is the user's decision on a worktree whose removal deletes something.
// LossHash is the loss_hash of the preview the user saw.
type ArchiveOptions struct {
	RemoveWorktree bool   `json:"remove_worktree"`
	LossHash       string `json:"loss_hash"`
	// KeepWorktree is the user's explicit "keep": the worktree is left alone even if its
	// removal would now delete nothing.
	KeepWorktree bool `json:"keep_worktree"`
}

// Why a worktree was kept.
const (
	KeptBlockers    = "blockers"           // removal impossible (uncommitted work, detached commits, location)
	KeptUnconfirmed = "unconfirmed_losses" // removal would delete something the user did not confirm
	KeptError       = "error"              // git could not finish; retry with worktree/remove
	KeptByUser      = "user_choice"        // the user chose to keep it
)

// WorktreeOutcome is what archive or removal did with the task's worktree.
type WorktreeOutcome struct {
	Removed       bool   `json:"removed"`
	KeptReason    string `json:"kept_reason,omitempty"`
	BranchDeleted bool   `json:"branch_deleted"`
	BranchReason  string `json:"branch_reason,omitempty"`
}

// TaskResult is a task plus, when the action touched it, what happened to its worktree.
type TaskResult struct {
	domain.Task
	Worktree *WorktreeOutcome
}

// hasLiveWorktree reports whether the task has a worktree hostd has not removed.
func hasLiveWorktree(t domain.Task) bool {
	return t.WorktreePath != "" && t.WorktreeRemovedAt == nil
}

// claimWorktree marks the task's worktree busy; a verify command running in it refuses
// the claim, so its folder is not removed under it. Callers hold lc.mu.
func (lc *Lifecycle) claimWorktreeLocked(id string) error {
	if lc.wtBusy[id] {
		return ErrWorktreeBusy
	}
	if lc.verify.isRunning(id) {
		return ErrVerifyRunning
	}
	if lc.wtBusy == nil {
		lc.wtBusy = map[string]bool{}
	}
	lc.wtBusy[id] = true
	return nil
}

// releaseWorktree clears the busy mark; deferred, so a panic in git work cannot leave the
// task refusing every action until hostd restarts.
func (lc *Lifecycle) releaseWorktree(id string) {
	lc.mu.Lock()
	delete(lc.wtBusy, id)
	lc.mu.Unlock()
}

// WorktreePreview reports what removing a finished task's worktree would block on or delete.
func (lc *Lifecycle) WorktreePreview(ctx context.Context, id string) (workspace.Preview, error) {
	t, err := lc.Get(ctx, id)
	if err != nil {
		return workspace.Preview{}, err
	}
	if t.WorktreePath == "" {
		return workspace.Preview{}, fmt.Errorf("%w: the task has no worktree", ErrInvalidState)
	}
	if !t.Status.Terminal() {
		return workspace.Preview{}, fmt.Errorf("%w: the agent is still active", ErrInvalidState)
	}
	return lc.d.Workspace.PreviewRemoval(t.RepoPath, t.WorktreePath, t.Branch, t.BaseCommit)
}

// Archive hides a finished task from the default list and settles its worktree: removed
// when that deletes nothing, or when the user confirmed the exact loss list (opt.LossHash);
// kept otherwise, with an Inbox entry saying why. A confirmation for a loss list that has
// since changed is refused with a *PreviewError and the task stays unarchived.
func (lc *Lifecycle) Archive(ctx context.Context, id, actor string, opt ArchiveOptions) (TaskResult, error) {
	lc.mu.Lock()
	t, err := lc.Get(ctx, id)
	if err != nil {
		lc.mu.Unlock()
		return TaskResult{Task: t}, err
	}
	if !t.Status.Terminal() {
		lc.mu.Unlock()
		return TaskResult{Task: t}, fmt.Errorf("%w: only finished tasks can be archived", ErrInvalidState)
	}
	if !hasLiveWorktree(t) || opt.KeepWorktree {
		defer lc.mu.Unlock()
		if lc.wtBusy[id] {
			return TaskResult{Task: t}, ErrWorktreeBusy
		}
		if err := lc.d.Tasks.Archive(ctx, t.ID, nil); err != nil {
			return TaskResult{Task: t}, err
		}
		t.Archived = true
		if !hasLiveWorktree(t) {
			lc.d.Audit.Record(ctx, actor, "task.archive", t.ID, "")
			return TaskResult{Task: t}, nil
		}
		lc.d.Audit.Record(ctx, actor, "task.archive", t.ID, "worktree=kept reason=user_choice")
		return TaskResult{Task: t, Worktree: &WorktreeOutcome{KeptReason: KeptByUser}}, nil
	}
	if err := lc.claimWorktreeLocked(id); err != nil {
		lc.mu.Unlock()
		return TaskResult{Task: t}, err
	}
	lc.mu.Unlock()

	defer lc.releaseWorktree(id)
	out, p, err := lc.settleWorktree(ctx, t, true, opt.RemoveWorktree, opt.LossHash)
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if err != nil {
		return TaskResult{Task: t}, err
	}
	var removedAt *time.Time
	if out.Removed {
		now := lc.d.Now()
		removedAt = &now
	}
	if err := lc.d.Tasks.Archive(ctx, t.ID, removedAt); err != nil {
		return TaskResult{Task: t}, err
	}
	lc.d.Audit.Record(ctx, actor, "task.archive", t.ID, outcomeAudit(out, p))
	if out.KeptReason != "" {
		lc.warnKept(ctx, t, out, p)
	}
	t.Archived, t.WorktreeRemovedAt = true, removedAt
	return TaskResult{Task: lc.reread(ctx, t), Worktree: &out}, nil
}

// RemoveWorktree removes the worktree a finished task kept, under the same rules as
// Archive; anything that stops the removal (blockers, an unconfirmed or changed loss list)
// is a *PreviewError.
func (lc *Lifecycle) RemoveWorktree(ctx context.Context, id, actor, lossHash string) (TaskResult, error) {
	lc.mu.Lock()
	t, err := lc.Get(ctx, id)
	if err != nil {
		lc.mu.Unlock()
		return TaskResult{Task: t}, err
	}
	if !t.Status.Terminal() {
		lc.mu.Unlock()
		return TaskResult{Task: t}, fmt.Errorf("%w: the agent is still active", ErrInvalidState)
	}
	if !hasLiveWorktree(t) {
		lc.mu.Unlock()
		return TaskResult{Task: t}, fmt.Errorf("%w: the task has no worktree to remove", ErrInvalidState)
	}
	if err := lc.claimWorktreeLocked(id); err != nil {
		lc.mu.Unlock()
		return TaskResult{Task: t}, err
	}
	lc.mu.Unlock()

	defer lc.releaseWorktree(id)
	out, p, err := lc.settleWorktree(ctx, t, false, true, lossHash)
	lc.mu.Lock()
	defer lc.mu.Unlock()
	if err != nil {
		return TaskResult{Task: t}, err
	}
	if out.Removed {
		now := lc.d.Now()
		if err := lc.d.Tasks.SetWorktreeRemovedAt(ctx, t.ID, &now); err != nil {
			return TaskResult{Task: t}, err
		}
		t.WorktreeRemovedAt = &now
	}
	lc.d.Audit.Record(ctx, actor, "task.worktree_remove", t.ID, outcomeAudit(out, p))
	return TaskResult{Task: lc.reread(ctx, t), Worktree: &out}, nil
}

// reread returns the stored task after a change that already committed. When the read
// fails (Get logs it) it returns known, the caller's copy with the change applied, and
// no error: reporting a failure would invite a retry of a change that is already done.
func (lc *Lifecycle) reread(ctx context.Context, known domain.Task) domain.Task {
	if t, err := lc.Get(ctx, known.ID); err == nil {
		return t
	}
	return known
}

// settleWorktree decides and carries out what happens to the task's worktree, with one
// preview: removal itself re-checks right before git runs. Without a confirmation only a
// removal that deletes nothing is attempted. Archiving (archiving=true) never fails for a
// worktree that has to stay: it is kept with a reason, except that a confirmation for a
// loss list that has changed is refused. An explicit removal (archiving=false) is refused
// with a *PreviewError instead of keeping. No git call runs under lc.mu; the caller holds the
// task's busy mark.
func (lc *Lifecycle) settleWorktree(ctx context.Context, t domain.Task, archiving, confirmed bool, hash string) (WorktreeOutcome, workspace.Preview, error) {
	var out WorktreeOutcome
	lc.waitSessionGone(ctx, t)
	if !confirmed {
		hash = workspace.NoLossHash
	}
	res, p, err := lc.d.Workspace.RemoveWorktree(t.RepoPath, t.WorktreePath, t.Branch, t.BaseCommit, hash)
	changed, blocked := errors.Is(err, workspace.ErrPreviewChanged), errors.Is(err, workspace.ErrRemovalBlocked)
	switch {
	case err == nil:
		return WorktreeOutcome{Removed: true, BranchDeleted: res.BranchDeleted, BranchReason: res.BranchReason}, p, nil
	case !archiving && (changed || blocked), changed && confirmed:
		return out, p, &PreviewError{Err: err, Preview: p}
	case changed:
		out.KeptReason = KeptUnconfirmed
	case blocked:
		out.KeptReason = KeptBlockers
	case archiving: // git failed (preview or removal): keep, say why, the user can retry
		out.KeptReason = KeptError
		p.Blockers = append(p.Blockers, workspace.Blocker{Kind: KeptError, Message: err.Error()})
	default:
		return out, p, err
	}
	return out, p, nil
}

// sessionGoneWait bounds how long removal waits for a closed agent session to go away.
const sessionGoneWait = 5 * time.Second

// waitSessionGone closes the task's terminal session if it is still there (a task cancelled
// a moment ago is closed a few seconds later) and waits until tmux reports it gone, so the
// agent no longer writes into the worktree while it is inspected and removed.
func (lc *Lifecycle) waitSessionGone(ctx context.Context, t domain.Task) {
	s, err := lc.Session(ctx, t.SessionID)
	if err != nil {
		return
	}
	if st, err := lc.d.Runner.State(s.TmuxSession); err != nil || !st.Exists {
		return
	}
	lc.closeSession(s)
	lc.d.Sessions.SetState(ctx, s.ID, domain.SessionEnded, lc.d.Now())
	for deadline := time.Now().Add(sessionGoneWait); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if st, err := lc.d.Runner.State(s.TmuxSession); err != nil || !st.Exists {
			return
		}
	}
}

// outcomeAudit summarises a worktree outcome for the audit log: counts only, no file names.
func outcomeAudit(out WorktreeOutcome, p workspace.Preview) string {
	wt, branch := "removed", "kept"
	if !out.Removed {
		wt = "kept reason=" + out.KeptReason
	}
	if out.BranchDeleted {
		branch = "deleted"
	}
	return fmt.Sprintf("worktree=%s branch=%s losses=%d blockers=%d", wt, branch, len(p.Losses), len(p.Blockers))
}

// warnKept tells the user, in the Inbox only, why archiving kept the worktree.
func (lc *Lifecycle) warnKept(ctx context.Context, t domain.Task, out WorktreeOutcome, p workspace.Preview) {
	var lines []string
	for _, b := range p.Blockers {
		lines = append(lines, b.Message)
		for _, path := range b.Paths {
			lines = append(lines, "  "+path)
		}
	}
	if out.KeptReason == KeptUnconfirmed {
		lines = append(lines, "Removing it would delete:")
		for _, l := range p.Losses {
			lines = append(lines, "  "+lossLine(l))
		}
	}
	lc.d.Events.Publish(ctx, event.Draft{Type: event.WorktreeWarning, Source: "task-manager", Severity: event.SevWarning, TaskID: t.ID,
		Message: t.Title + ": archived, worktree kept",
		Payload: map[string]any{"kind": "worktree_kept", "reason": out.KeptReason, "detail": warningDetail(lines)}})
}

func lossLine(l workspace.Loss) string {
	switch l.Kind {
	case workspace.LossReflog:
		return fmt.Sprintf("%d commits only in this worktree's history", l.Commits)
	case workspace.LossNested:
		return l.Path + " — nested repository"
	case workspace.LossTooLarge:
		return l.Path + " — too large to compare"
	}
	return fmt.Sprintf("%s — %d files, %s", l.Path, l.Files, humanBytes(l.Bytes))
}

func humanBytes(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1f MB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1f KB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%d B", n)
}

// restoreWorktreeLocked recreates the worktree of a task whose folder is gone (removed on
// archive, or by hand) at the same path, so the agent resumes in the same working
// directory, and copies the .worktreeinclude files again. Callers hold lc.mu.
func (lc *Lifecycle) restoreWorktreeLocked(ctx context.Context, t *domain.Task) error {
	if t.WorktreePath == "" {
		return nil
	}
	if _, err := os.Lstat(t.WorktreePath); !errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err := lc.d.Workspace.RestoreWorktree(t.RepoPath, t.WorktreePath, t.Branch, t.BaseCommit); err != nil {
		return fmt.Errorf("could not recreate the worktree: %w", err)
	}
	// Saved at once: the worktree exists again whatever happens to the launch.
	if err := lc.d.Tasks.SetWorktreeRemovedAt(ctx, t.ID, nil); err != nil {
		return err
	}
	t.WorktreeRemovedAt = nil
	lc.d.Audit.Record(ctx, "task-manager", "worktree.restore", t.ID, "branch="+t.Branch)
	lc.prepareWorktree(ctx, *t)
	return nil
}
