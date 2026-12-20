package task

import (
	"context"
	"fmt"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

// Monitor watches agent sessions: it records agents that exited or vanished, announces
// startup prompts no hook can report, alerts about running tasks that went quiet, starts queued tasks when slots free up and
// reconciles tasks after a daemon restart.
type Monitor struct {
	*shared
	lc *Lifecycle // launches queued tasks
}

// Run polls agent sessions until ctx ends: it detects finished or vanished agent
// processes and starts queued tasks when slots free up. When AutoArchiveAfter is set it
// also archives idle finished tasks, hourly, in its own goroutine so a slow git preview
// never delays the session poll.
func (mon *Monitor) Run(ctx context.Context) {
	if mon.opt.AutoArchiveAfter > 0 {
		archived := make(chan struct{})
		go func() { defer close(archived); mon.archiveLoop(ctx) }()
		defer func() { <-archived }() // shutdown waits for the task being archived, if any
	}
	tick := time.NewTicker(mon.opt.PollInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			mon.Poll(ctx)
		}
	}
}

// Poll checks every active task's session once.
func (mon *Monitor) Poll(ctx context.Context) {
	ctx = context.WithoutCancel(ctx) // a poll started before shutdown finishes its writes
	tasks, err := mon.lc.List(ctx, ListFilter{ActiveOnly: true, IncludeArchived: true, Limit: 500})
	if err != nil {
		return
	}
	for _, t := range tasks {
		if !t.Status.Active() {
			continue
		}
		if mon.checkSession(ctx, t.ID, false) == "alive" {
			mon.watchStartupPrompt(ctx, t.ID)
			mon.watchStall(ctx, t.ID)
		}
	}
	mon.schedule(ctx)
}

// startupPromptWindow bounds how long after launch the screen is checked for a startup
// prompt, so later agent output that merely quotes a prompt's text is not mistaken for one.
const startupPromptWindow = 2 * time.Minute

// watchStartupPrompt covers the gap before the first hook: a provider startup screen (such
// as Codex's hook or folder trust question) waits for the user while no hook can report
// it. It moves the task to WAITING_FOR_APPROVAL with an Inbox item and alert, and back to
// RUNNING once the screen is gone. The first hook ends the watch (see HandleHook).
func (mon *Monitor) watchStartupPrompt(ctx context.Context, taskID string) {
	t, err := mon.Get(ctx, taskID)
	if err != nil || t.Mode != agent.ModeInteractive || t.SessionID == "" {
		return
	}
	if _, hooked := mon.hooked.Load(t.SessionID); hooked {
		return
	}
	prov, err := mon.d.Providers.Get(t.Provider)
	if err != nil {
		return
	}
	det, ok := prov.(agent.PromptDetector)
	if !ok {
		return
	}
	s, err := mon.Session(ctx, t.SessionID)
	if err != nil {
		return
	}
	announced, _ := mon.prompts.Load(s.ID)
	if announced == nil && mon.d.Now().Sub(s.CreatedAt) > startupPromptWindow {
		return
	}
	screen, err := mon.d.Runner.Capture(s.TmuxSession, 0, false)
	if err != nil {
		return
	}
	p, found := det.DetectPrompt(screen)
	switch {
	case found && p.Kind != announced:
		// Marked announced only once stored, so a failed write is announced again next poll.
		if mon.announce(ctx, t.ID, domain.StatusWaitingForApproval, "waiting at a terminal prompt: "+p.Label,
			event.Draft{Type: event.AgentPermission, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID,
				SessionID: s.ID, Message: t.Title + ": " + p.Label + " — answer it in the Terminal tab",
				Payload: map[string]any{"terminal_prompt": p.Kind, "prompt_label": p.Label}},
			domain.StatusRunning, domain.StatusWaitingForInput) {
			mon.prompts.Store(s.ID, p.Kind)
		}
	case !found && announced != nil:
		mon.clearStartupPrompt(ctx, t.ID, s.ID)
	}
}

// checkSession reconciles one task with its tmux session. afterRestart changes the
// wording used when the session is missing.
func (mon *Monitor) checkSession(ctx context.Context, taskID string, afterRestart bool) string {
	mon.mu.Lock()
	defer mon.mu.Unlock()
	t, err := mon.Get(ctx, taskID)
	if err != nil || !t.Status.Active() {
		return "skipped"
	}
	s, err := mon.Session(ctx, t.SessionID)
	if err != nil {
		mon.lostLocked(ctx, &t, nil, "no session record", afterRestart)
		return "lost"
	}
	st, err := mon.d.Runner.State(s.TmuxSession)
	if err != nil {
		mon.d.Log.Warn("terminal state check failed", "session", s.TmuxSession, "err", err)
		return "unknown"
	}
	switch {
	case !st.Exists:
		mon.lostLocked(ctx, &t, &s, "terminal session "+s.TmuxSession+" no longer exists", afterRestart)
		return "lost"
	case st.Dead:
		mon.finishLocked(ctx, &t, &s, st.ExitStatus)
		return "finished"
	default:
		return "alive"
	}
}

func (mon *Monitor) lostLocked(ctx context.Context, t *domain.Task, s *domain.AgentSession, why string, afterRestart bool) {
	reason := "agent session lost: " + why
	if afterRestart {
		reason = "unrecoverable after daemon restart: " + why
	}
	var notices []event.Draft
	if s != nil {
		mon.d.Sessions.SetState(ctx, s.ID, domain.SessionLost, mon.d.Now())
		notices = append(notices, event.Draft{Type: event.SessionDisconnected, Source: "session-manager", Severity: event.SevWarning,
			TaskID: t.ID, SessionID: s.ID, Message: fmt.Sprintf("%s: terminal session %s disappeared", t.Title, s.TmuxSession)})
	}
	notices = append(notices, event.Draft{Type: event.AgentFailed, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID,
		SessionID: t.SessionID, Message: fmt.Sprintf("%s failed: %s", t.Title, reason)})
	mon.transitionLocked(ctx, t, domain.StatusFailed, reason, TransitionFacts{}, notices...)
	mon.d.Approvals.CancelForTask(ctx, t.ID, "agent session lost")
}

// finishLocked records an exited agent process and collects provider usage.
func (mon *Monitor) finishLocked(ctx context.Context, t *domain.Task, s *domain.AgentSession, code int) {
	mon.d.Sessions.SetState(ctx, s.ID, domain.SessionExited, mon.d.Now())
	mon.collectUsage(ctx, *t, *s)
	facts := TransitionFacts{ExitCode: &code}
	if t.ProviderSessionID == "" {
		if p, err := mon.d.Providers.Get(t.Provider); err == nil {
			if f, ok := p.(interface{ SessionIDFromLog(string) string }); ok {
				if id := f.SessionIDFromLog(jsonLogPath(*s)); id != "" {
					facts.ProviderSessionID = id
					mon.d.Sessions.SetProviderSessionID(ctx, s.ID, id)
				}
			}
		}
	}
	mon.d.Approvals.CancelForTask(ctx, t.ID, "agent exited")
	if code == 0 {
		mon.transitionLocked(ctx, t, domain.StatusCompleted, "agent exited normally", facts,
			event.Draft{Type: event.AgentCompleted, Source: t.Provider, TaskID: t.ID, SessionID: s.ID,
				Message: t.Title + " completed", Payload: map[string]any{"exit_code": code}})
		return
	}
	mon.transitionLocked(ctx, t, domain.StatusFailed, fmt.Sprintf("agent exited with code %d", code), facts,
		event.Draft{Type: event.AgentFailed, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID, SessionID: s.ID,
			Message: fmt.Sprintf("%s failed (exit code %d)", t.Title, code), Payload: map[string]any{"exit_code": code}})
}

// schedule starts queued tasks while slots are free (oldest first). When the active count
// cannot be read it stops (activeCount logs it); the next poll tries again.
func (mon *Monitor) schedule(ctx context.Context) {
	mon.mu.Lock()
	defer mon.mu.Unlock()
	tried := map[string]bool{} // a task whose launch could not be stored stays queued: try it once per call
	for {
		if n, err := mon.activeCount(ctx); err != nil || n >= int64(mon.opt.MaxConcurrent) {
			return
		}
		t, ok, err := mon.d.Tasks.OldestQueued(ctx)
		if err != nil || !ok || tried[t.ID] {
			return
		}
		tried[t.ID] = true
		if err := mon.lc.launchLocked(ctx, &t, ""); err != nil {
			mon.d.Log.Warn("queued task failed to launch", "task", t.ID, "err", err)
		}
	}
}

// RecoveryReport summarises reconciliation after a daemon restart.
type RecoveryReport struct {
	Reattached       []string `json:"reattached"`
	Finished         []string `json:"finished"`
	Unrecoverable    []string `json:"unrecoverable"`
	Queued           int      `json:"queued"`
	ExpiredApprovals int64    `json:"expired_approvals"`
}

// Recover reconciles persisted tasks with the real tmux sessions. A task counts as
// reattached only after its tmux session and live agent pane were verified.
// Nothing is re-run automatically.
func (mon *Monitor) Recover(ctx context.Context) RecoveryReport {
	rep := RecoveryReport{}
	rep.ExpiredApprovals = mon.d.Approvals.ExpireAllPending(ctx, "daemon restarted; the provider hook is no longer waiting")
	tasks, _ := mon.lc.List(ctx, ListFilter{ActiveOnly: true, IncludeArchived: true, Limit: 500})
	for _, t := range tasks {
		if t.Status == domain.StatusQueued {
			rep.Queued++
			continue
		}
		switch mon.checkSession(ctx, t.ID, true) {
		case "alive":
			rep.Reattached = append(rep.Reattached, t.ID)
		case "finished":
			rep.Finished = append(rep.Finished, t.ID)
		case "lost":
			rep.Unrecoverable = append(rep.Unrecoverable, t.ID)
		}
	}
	mon.d.Log.Info("task recovery", "reattached", len(rep.Reattached), "finished", len(rep.Finished),
		"unrecoverable", len(rep.Unrecoverable), "queued", rep.Queued, "expired_approvals", rep.ExpiredApprovals)
	return rep
}

// autoArchiveEvery is how often idle finished tasks are looked for (a variable for tests).
// One round looks at up to autoArchiveScan of them, least recently active first, and
// archives at most autoArchiveBatch: tasks that must stay (losses, blockers) do not use up
// the round, and the rest wait for the next one.
var autoArchiveEvery = time.Hour

const (
	autoArchiveScan  = 200
	autoArchiveBatch = 20
)

func (mon *Monitor) archiveLoop(ctx context.Context) {
	tick := time.NewTicker(autoArchiveEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			mon.autoArchive(ctx)
		}
	}
}

// autoArchive archives finished, unarchived tasks with no activity for AutoArchiveAfter,
// as the user `system`, by the rules of a plain Archive. A task is left exactly as it is
// (not archived, no Inbox entry) when it still has a pending approval, or when removing its
// worktree is blocked or would delete anything: only the user decides about a loss. Once
// ctx ends no further task is started; the one in progress finishes its writes.
func (mon *Monitor) autoArchive(ctx context.Context) {
	if mon.opt.AutoArchiveAfter <= 0 {
		return
	}
	cutoff := mon.d.Now().Add(-mon.opt.AutoArchiveAfter)
	wctx := context.WithoutCancel(ctx)
	ts, err := mon.d.Tasks.IdleFinished(wctx, cutoff, autoArchiveScan)
	if err != nil {
		mon.d.Log.Warn("auto-archive: listing idle tasks failed", "err", err)
		return
	}
	archived, left := 0, 0
	for _, t := range ts {
		if ctx.Err() != nil || archived == autoArchiveBatch {
			break
		}
		if why := mon.autoArchiveBlocker(wctx, t.ID, cutoff); why != "" {
			mon.d.Log.Debug("auto-archive: task left as it is", "task", t.ID, "reason", why)
			left++
			continue
		}
		if _, err := mon.lc.Archive(wctx, t.ID, "system", ArchiveOptions{}); err != nil {
			mon.d.Log.Warn("auto-archive failed", "task", t.ID, "err", err)
			left++
			continue
		}
		archived++
	}
	if archived+left > 0 {
		mon.d.Log.Info("auto-archive", "archived", archived, "left", left)
	}
}

// autoArchiveBlocker says why the task must not be archived automatically ("" when it
// may be). It reads the task again: it may have been resumed since it was listed.
func (mon *Monitor) autoArchiveBlocker(ctx context.Context, id string, cutoff time.Time) string {
	t, err := mon.lc.Get(ctx, id)
	switch {
	case err != nil:
		return "task read failed: " + err.Error()
	case !t.Status.Terminal() || t.Archived || !t.LastActivityAt.Before(cutoff):
		return "active again"
	case mon.d.Approvals.PendingForTask(ctx, t.ID):
		return "pending approval"
	case !hasLiveWorktree(t):
		return ""
	}
	p, err := mon.lc.WorktreePreview(ctx, t.ID)
	switch {
	case err != nil:
		return "worktree preview failed: " + err.Error()
	case len(p.Blockers) > 0:
		return fmt.Sprintf("worktree removal blocked (%d)", len(p.Blockers))
	case len(p.Losses) > 0:
		return fmt.Sprintf("removing the worktree would delete files (%d)", len(p.Losses))
	}
	return ""
}
