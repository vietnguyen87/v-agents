package task

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"personal-ai-workspace/internal/agent"
	"personal-ai-workspace/internal/approval"
	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/security"
)

// Run polls agent sessions until ctx ends: it detects finished or vanished agent
// processes and starts queued tasks when slots free up.
func (m *Manager) Run(ctx context.Context) {
	tick := time.NewTicker(m.opt.PollInterval)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			m.Poll(ctx)
		}
	}
}

// Poll checks every active task's session once.
func (m *Manager) Poll(ctx context.Context) {
	ctx = context.WithoutCancel(ctx) // a poll started before shutdown finishes its writes
	tasks, err := m.List(ctx, ListFilter{ActiveOnly: true, IncludeArchived: true, Limit: 500})
	if err != nil {
		return
	}
	for _, t := range tasks {
		if !t.Status.Active() {
			continue
		}
		if m.checkSession(ctx, t.ID, false) == "alive" {
			m.watchStartupPrompt(ctx, t.ID)
		}
	}
	m.schedule(ctx)
}

// startupPromptWindow bounds how long after launch the screen is checked for a startup
// prompt, so later agent output that merely quotes a prompt's text is not mistaken for one.
const startupPromptWindow = 2 * time.Minute

// watchStartupPrompt covers the gap before the first hook: a provider startup screen (such
// as Codex's hook or folder trust question) waits for the user while no hook can report
// it. It moves the task to WAITING_FOR_APPROVAL with an Inbox item and alert, and back to
// RUNNING once the screen is gone. The first hook ends the watch (see HandleHook).
func (m *Manager) watchStartupPrompt(ctx context.Context, taskID string) {
	t, err := m.Get(ctx, taskID)
	if err != nil || t.Mode != agent.ModeInteractive || t.SessionID == "" {
		return
	}
	if _, hooked := m.hooked.Load(t.SessionID); hooked {
		return
	}
	prov, err := m.d.Providers.Get(t.Provider)
	if err != nil {
		return
	}
	det, ok := prov.(agent.PromptDetector)
	if !ok {
		return
	}
	s, err := m.Session(ctx, t.SessionID)
	if err != nil {
		return
	}
	announced, _ := m.prompts.Load(s.ID)
	if announced == nil && m.d.Now().Sub(s.CreatedAt) > startupPromptWindow {
		return
	}
	screen, err := m.d.Runner.Capture(s.TmuxSession, 0, false)
	if err != nil {
		return
	}
	p, found := det.DetectPrompt(screen)
	switch {
	case found && p.Kind != announced:
		m.prompts.Store(s.ID, p.Kind)
		m.setStatusIf(ctx, t.ID, domain.StatusWaitingForApproval, "waiting at a terminal prompt: "+p.Label,
			domain.StatusRunning, domain.StatusWaitingForInput)
		m.d.Events.Publish(ctx, event.Draft{Type: event.AgentPermission, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID,
			SessionID: s.ID, Message: t.Title + ": " + p.Label + " — answer it in the Terminal tab",
			Payload: map[string]any{"terminal_prompt": p.Kind, "prompt_label": p.Label}})
	case !found && announced != nil:
		m.clearStartupPrompt(ctx, t.ID, s.ID)
	}
}

// clearStartupPrompt ends an announced startup prompt wait for the session.
func (m *Manager) clearStartupPrompt(ctx context.Context, taskID, sessionID string) {
	if _, ok := m.prompts.LoadAndDelete(sessionID); ok {
		m.setStatusIf(ctx, taskID, domain.StatusRunning, "terminal prompt answered", domain.StatusWaitingForApproval)
	}
}

// checkSession reconciles one task with its tmux session. afterRestart changes the
// wording used when the session is missing.
func (m *Manager) checkSession(ctx context.Context, taskID string, afterRestart bool) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.Get(ctx, taskID)
	if err != nil || !t.Status.Active() {
		return "skipped"
	}
	s, err := m.Session(ctx, t.SessionID)
	if err != nil {
		m.lostLocked(ctx, &t, nil, "no session record", afterRestart)
		return "lost"
	}
	st, err := m.d.Runner.State(s.TmuxSession)
	if err != nil {
		m.d.Log.Warn("terminal state check failed", "session", s.TmuxSession, "err", err)
		return "unknown"
	}
	switch {
	case !st.Exists:
		m.lostLocked(ctx, &t, &s, "terminal session "+s.TmuxSession+" no longer exists", afterRestart)
		return "lost"
	case st.Dead:
		m.finishLocked(ctx, &t, &s, st.ExitStatus)
		return "finished"
	default:
		return "alive"
	}
}

func (m *Manager) lostLocked(ctx context.Context, t *domain.Task, s *domain.AgentSession, why string, afterRestart bool) {
	reason := "agent session lost: " + why
	if afterRestart {
		reason = "unrecoverable after daemon restart: " + why
	}
	if s != nil {
		m.d.Sessions.SetState(ctx, s.ID, domain.SessionLost, m.d.Now())
		m.d.Events.Publish(ctx, event.Draft{Type: event.SessionDisconnected, Source: "session-manager", Severity: event.SevWarning,
			TaskID: t.ID, SessionID: s.ID, Message: fmt.Sprintf("%s: terminal session %s disappeared", t.Title, s.TmuxSession)})
	}
	m.transitionLocked(ctx, t, domain.StatusFailed, reason, TransitionFacts{})
	m.d.Approvals.CancelForTask(ctx, t.ID, "agent session lost")
	m.d.Events.Publish(ctx, event.Draft{Type: event.AgentFailed, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID,
		SessionID: t.SessionID, Message: fmt.Sprintf("%s failed: %s", t.Title, reason)})
}

// finishLocked records an exited agent process and collects provider usage.
func (m *Manager) finishLocked(ctx context.Context, t *domain.Task, s *domain.AgentSession, code int) {
	m.d.Sessions.SetState(ctx, s.ID, domain.SessionExited, m.d.Now())
	m.collectUsage(ctx, *t, *s)
	facts := TransitionFacts{ExitCode: &code}
	if t.ProviderSessionID == "" {
		if p, err := m.d.Providers.Get(t.Provider); err == nil {
			if f, ok := p.(interface{ SessionIDFromLog(string) string }); ok {
				if id := f.SessionIDFromLog(jsonLogPath(*s)); id != "" {
					facts.ProviderSessionID = id
					m.d.Sessions.SetProviderSessionID(ctx, s.ID, id)
				}
			}
		}
	}
	m.d.Approvals.CancelForTask(ctx, t.ID, "agent exited")
	if code == 0 {
		m.transitionLocked(ctx, t, domain.StatusCompleted, "agent exited normally", facts)
		m.d.Events.Publish(ctx, event.Draft{Type: event.AgentCompleted, Source: t.Provider, TaskID: t.ID, SessionID: s.ID,
			Message: t.Title + " completed", Payload: map[string]any{"exit_code": code}})
		return
	}
	m.transitionLocked(ctx, t, domain.StatusFailed, fmt.Sprintf("agent exited with code %d", code), facts)
	m.d.Events.Publish(ctx, event.Draft{Type: event.AgentFailed, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID, SessionID: s.ID,
		Message: fmt.Sprintf("%s failed (exit code %d)", t.Title, code), Payload: map[string]any{"exit_code": code}})
}

func (m *Manager) collectUsage(ctx context.Context, t domain.Task, s domain.AgentSession) {
	p, err := m.d.Providers.Get(t.Provider)
	if err != nil {
		return
	}
	src := agent.UsageSource{}
	if t.Mode == agent.ModeHeadless {
		src.LogPath = jsonLogPath(s)
	}
	if tp, ok := m.transcripts.Load(t.ID); ok {
		src.TranscriptPath = tp.(string)
	}
	u, err := p.Usage(src)
	if err != nil || u == nil {
		return
	}
	if err := m.d.Usage.Record(ctx, t.ID, t.Provider, s.ID, u); err == nil {
		m.d.Events.Publish(ctx, event.Draft{Type: event.UsageUpdated, Source: t.Provider, TaskID: t.ID, SessionID: s.ID,
			Message: fmt.Sprintf("%s usage: %d in / %d out tokens", t.Title, u.InputTokens, u.OutputTokens)})
	}
}

// schedule starts queued tasks while slots are free (oldest first).
func (m *Manager) schedule(ctx context.Context) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for m.activeCount(ctx) < int64(m.opt.MaxConcurrent) {
		t, ok, err := m.d.Tasks.OldestQueued(ctx)
		if err != nil || !ok {
			return
		}
		if err := m.launchLocked(ctx, &t, ""); err != nil {
			m.d.Log.Warn("queued task failed to launch", "task", t.ID, "err", err)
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
func (m *Manager) Recover(ctx context.Context) RecoveryReport {
	rep := RecoveryReport{}
	rep.ExpiredApprovals = m.d.Approvals.ExpireAllPending(ctx, "daemon restarted; the provider hook is no longer waiting")
	tasks, _ := m.List(ctx, ListFilter{ActiveOnly: true, IncludeArchived: true, Limit: 500})
	for _, t := range tasks {
		if t.Status == domain.StatusQueued {
			rep.Queued++
			continue
		}
		switch m.checkSession(ctx, t.ID, true) {
		case "alive":
			rep.Reattached = append(rep.Reattached, t.ID)
		case "finished":
			rep.Finished = append(rep.Finished, t.ID)
		case "lost":
			rep.Unrecoverable = append(rep.Unrecoverable, t.ID)
		}
	}
	m.d.Log.Info("task recovery", "reattached", len(rep.Reattached), "finished", len(rep.Finished),
		"unrecoverable", len(rep.Unrecoverable), "queued", rep.Queued, "expired_approvals", rep.ExpiredApprovals)
	return rep
}

// HandleHook processes one provider hook event. For permission requests it blocks
// until the user decides, the request expires, the task ends, or ctx ends (the hook
// process went away: the agent stopped waiting for it).
func (m *Manager) HandleHook(ctx context.Context, provider, hookEvent, taskID, token string, body []byte) (agent.HookDecision, error) {
	// ctx ends when the hook process goes away; what the hook already reported is still
	// recorded, so store work runs on wctx.
	wctx := context.WithoutCancel(ctx)
	t, err := m.Get(wctx, taskID)
	if err != nil {
		return agent.HookDecision{}, err
	}
	if t.HookTokenHash == "" || !security.EqualHash(t.HookTokenHash, security.HashSecret(token)) || t.Provider != provider {
		return agent.HookDecision{}, ErrHookUnauthorized
	}
	var p map[string]any
	if len(body) > 0 {
		if err := json.Unmarshal(body, &p); err != nil {
			return agent.HookDecision{}, fmt.Errorf("hook payload is not JSON: %w", err)
		}
	}
	// A hook means the agent is past its startup screens.
	m.hooked.Store(t.SessionID, true)
	m.clearStartupPrompt(wctx, t.ID, t.SessionID)
	if tp := agent.Str(p, "transcript_path"); tp != "" {
		m.transcripts.Store(t.ID, tp)
	}
	if err := m.d.Tasks.Touch(wctx, t.ID, m.d.Now()); err != nil {
		m.d.Log.Warn("recording task activity failed", "task", t.ID, "err", err)
	}

	// Any event may carry the session id: SessionStart can be lost (e.g. it arrives before the
	// launch has stored the hook token), and Codex only reports its id through hooks.
	if sid := agent.Str(p, "session_id"); sid != "" && t.ProviderSessionID == "" {
		if err := m.d.Tasks.SetProviderSessionID(wctx, t.ID, sid); err != nil {
			m.d.Log.Warn("recording the provider session id failed", "task", t.ID, "err", err)
		}
	}
	switch hookEvent {
	case "SessionStart":
		// handled above (session id)
	case "PostToolUse":
		m.closeAnsweredInTerminal(wctx, t, p)
		m.setStatusIf(wctx, t.ID, domain.StatusRunning, "agent is working", domain.StatusWaitingForInput, domain.StatusWaitingForApproval)
		m.observeCommands(wctx, t, hookEvent, p)
	case "PostToolUseFailure":
		m.closeAnsweredInTerminal(wctx, t, p)
		if interrupt, _ := p["is_interrupt"].(bool); interrupt && t.Provider == "claude" && t.Mode == agent.ModeInteractive &&
			!m.d.Approvals.PendingForTask(wctx, t.ID) {
			// Interrupted in the terminal: Claude waits at its prompt, as after hookGone.
			m.setStatusIf(wctx, t.ID, domain.StatusWaitingForInput, "tool interrupted in the terminal", domain.StatusRunning, domain.StatusWaitingForApproval)
		} else {
			m.setStatusIf(wctx, t.ID, domain.StatusRunning, "agent is working", domain.StatusWaitingForInput, domain.StatusWaitingForApproval)
		}
		m.observeCommands(wctx, t, hookEvent, p)
	case "UserPromptSubmit":
		m.setStatusIf(wctx, t.ID, domain.StatusRunning, "agent is working", domain.StatusWaitingForInput, domain.StatusWaitingForApproval)
	case "Notification":
		m.onNotification(wctx, t, p)
	case "Stop":
		m.observeCommands(wctx, t, hookEvent, p) // before onStop, so the phone redraws once with the checks
		m.onStop(wctx, t, p)
	case "SessionEnd":
		if s, err := m.Session(wctx, t.SessionID); err == nil {
			m.collectUsage(wctx, t, s)
		}
	case "PermissionRequest":
		return m.onPermission(ctx, t, p)
	default:
		return agent.HookDecision{}, fmt.Errorf("unsupported hook event %q", hookEvent)
	}
	return agent.HookDecision{}, nil
}

// setStatusIf transitions to `to` only when the task is currently in one of `from`.
func (m *Manager) setStatusIf(ctx context.Context, taskID string, to domain.TaskStatus, reason string, from ...domain.TaskStatus) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.Get(ctx, taskID)
	if err != nil {
		return false
	}
	for _, f := range from {
		if t.Status == f {
			return m.transitionLocked(ctx, &t, to, reason, TransitionFacts{}) == nil
		}
	}
	return false
}

func (m *Manager) onStop(ctx context.Context, t domain.Task, p map[string]any) {
	if s, err := m.Session(ctx, t.SessionID); err == nil {
		m.collectUsage(ctx, t, s)
	}
	if t.Mode != agent.ModeInteractive {
		return // headless runs finish when the process exits
	}
	// Stop means the turn is over, whatever the status says. Codex can end its turn while its
	// own approval request is still open; that approval stays answerable on the phone, but the
	// task must not keep showing "needs approval" once it expires and nothing is left to answer.
	if m.setStatusIf(ctx, t.ID, domain.StatusWaitingForInput, "agent finished its turn",
		domain.StatusRunning, domain.StatusWaitingForApproval) {
		m.d.Events.Publish(ctx, event.Draft{Type: event.AgentWaitingInput, Source: t.Provider, TaskID: t.ID, SessionID: t.SessionID,
			Message: t.Title + ": agent finished its turn and is waiting for your input", Payload: lastMessagePayload(p)})
	}
}

// lastMessageMax caps, in characters, the agent's final reply kept with a waiting-for-input event.
const lastMessageMax = 4000

// lastMessagePayload returns the agent's final reply from a Stop hook payload, so the user
// can read what to answer without the terminal. Secrets are masked before the cut, so a
// secret split by the cut is still masked. Returns nil when the payload has no reply.
func lastMessagePayload(p map[string]any) map[string]any {
	msg := strings.TrimSpace(agent.Str(p, "last_assistant_message"))
	if msg == "" {
		return nil
	}
	msg = security.Redact(msg)
	out := map[string]any{"last_message": msg}
	if r := []rune(msg); len(r) > lastMessageMax {
		out["last_message"] = string(r[:lastMessageMax])
		out["last_message_truncated"] = true
	}
	return out
}

func (m *Manager) onNotification(ctx context.Context, t domain.Task, p map[string]any) {
	msg := agent.Str(p, "message")
	kind := agent.Str(p, "notification_type")
	permission := kind == "permission_prompt" || (kind == "" && strings.Contains(strings.ToLower(msg), "permission"))
	if permission {
		if m.d.Approvals.PendingForTask(ctx, t.ID) {
			return // already announced with approve/reject actions
		}
		if m.setStatusIf(ctx, t.ID, domain.StatusWaitingForApproval, "provider prompt shown in terminal", domain.StatusRunning, domain.StatusWaitingForInput) {
			m.d.Events.Publish(ctx, event.Draft{Type: event.AgentPermission, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID,
				SessionID: t.SessionID, Message: t.Title + ": " + nonEmpty(msg, "agent needs permission") + " — answer in the terminal"})
		}
		return
	}
	if m.setStatusIf(ctx, t.ID, domain.StatusWaitingForInput, "agent is waiting for input", domain.StatusRunning) {
		m.d.Events.Publish(ctx, event.Draft{Type: event.AgentWaitingInput, Source: t.Provider, TaskID: t.ID, SessionID: t.SessionID,
			Message: t.Title + ": " + nonEmpty(msg, "agent is waiting for your input")})
	}
}

// closeAnsweredInTerminal closes a pending approval for the tool call that just ran: the
// agent shows its own prompt while the hook waits, and the user answered it there first.
func (m *Manager) closeAnsweredInTerminal(ctx context.Context, t domain.Task, p map[string]any) {
	tool := agent.Str(p, "tool_name")
	if tool == "" {
		return
	}
	for _, rec := range m.d.Approvals.CloseAnswered(ctx, t.ID, tool, approval.TargetFor(tool, agent.Obj(p, "tool_input")), "answered in the terminal") {
		m.announceAnsweredInTerminal(ctx, t, rec)
	}
}

func (m *Manager) announceAnsweredInTerminal(ctx context.Context, t domain.Task, rec domain.ApprovalRequest) {
	m.d.Audit.Record(ctx, "user", "approval.answered_in_terminal", rec.ID, approval.Describe(rec))
	m.d.Events.Publish(ctx, event.Draft{Type: event.ApprovalDecided, Source: "permission-manager", TaskID: t.ID, SessionID: t.SessionID,
		Message: fmt.Sprintf("%s: %s answered in the terminal", t.Title, rec.Action),
		Payload: map[string]any{"approval_id": rec.ID, "decision": string(domain.ApprovalAnswered)}})
}

// onPermission waits on ctx (the hook's request); store work runs on wctx, which outlives it.
func (m *Manager) onPermission(ctx context.Context, t domain.Task, p map[string]any) (agent.HookDecision, error) {
	wctx := context.WithoutCancel(ctx)
	tool := nonEmpty(agent.Str(p, "tool_name"), "tool")
	input := agent.Obj(p, "tool_input")
	rec, wait, err := m.d.Approvals.Create(wctx, approval.Request{TaskID: t.ID, SessionID: t.SessionID, Provider: t.Provider,
		Action: tool, ToolInput: input, Reason: agent.Str(input, "description")})
	if err != nil {
		return agent.HookDecision{}, err
	}
	defer m.d.Approvals.Release(rec.ID) // nobody listens once this returns
	m.setStatusIf(wctx, t.ID, domain.StatusWaitingForApproval, "waiting for approval of "+tool, domain.StatusRunning, domain.StatusWaitingForInput)
	sev := event.SevWarning
	if rec.RiskLevel == "high" {
		sev = event.SevCritical
	}
	m.d.Events.Publish(wctx, event.Draft{Type: event.AgentPermission, Source: t.Provider, Severity: sev, TaskID: t.ID, SessionID: t.SessionID,
		Message: t.Title + ": " + approval.Describe(rec),
		Payload: map[string]any{"approval_id": rec.ID, "action": rec.Action, "target": rec.Target, "risk_level": rec.RiskLevel, "expires_at": rec.ExpiresAt}})

	timer := time.NewTimer(rec.ExpiresAt.Sub(m.d.Now()))
	defer timer.Stop()
	expiry := timer.C
	late := false // Expire lost at the deadline; waiting for the winner's signal
	for {
		select {
		case d, ok := <-wait:
			if ctx.Err() != nil {
				// The hook went away as the decision arrived: nobody reads it.
				m.hookGone(wctx, t, rec)
				return agent.HookDecision{ApprovalID: rec.ID}, ctx.Err()
			}
			if !ok {
				return agent.HookDecision{Decision: "deny", Message: "Task was cancelled from the control center.", ApprovalID: rec.ID}, nil
			}
			if d.Settled {
				// Closed without an answer: answered in the terminal (closeAnsweredInTerminal
				// announced it) or expired by a decision that came too late.
				return agent.HookDecision{ApprovalID: rec.ID}, nil
			}
			verdict := "deny"
			if d.Allow {
				verdict = "allow"
			}
			out := agent.HookDecision{Decision: verdict, Message: d.Message, ApprovalID: rec.ID}
			if d.Answers != nil {
				// Claude needs the questions it asked echoed back with the answers. They come
				// from the live payload: the stored copy may be cut.
				out.UpdatedInput = map[string]any{"questions": input["questions"], "answers": d.Answers}
				verdict = string(domain.ApprovalAnswered)
			}
			m.setStatusIf(wctx, t.ID, domain.StatusRunning, "approval "+verdict+" delivered to provider", domain.StatusWaitingForApproval)
			m.d.Audit.Record(wctx, "user", "approval."+verdict, rec.ID, approval.Describe(rec))
			m.d.Events.Publish(wctx, event.Draft{Type: event.ApprovalDecided, Source: "permission-manager", TaskID: t.ID, SessionID: t.SessionID,
				Message: fmt.Sprintf("%s: %s %s (delivered to %s)", t.Title, verdict, rec.Action, t.Provider),
				Payload: map[string]any{"approval_id": rec.ID, "decision": verdict}})
			return out, nil
		case <-ctx.Done():
			m.hookGone(wctx, t, rec)
			return agent.HookDecision{ApprovalID: rec.ID}, ctx.Err()
		case <-expiry:
			if late {
				// No signal came (the expiry write failed, or the row was closed without
				// one): give no answer, so the provider's own prompt shows.
				return agent.HookDecision{ApprovalID: rec.ID}, nil
			}
			if !m.d.Approvals.Expire(wctx, rec.ID, "no answer before timeout") {
				// A decision closed the request at the deadline and signals wait right
				// after its write: deliver it instead of dropping it.
				late, expiry = true, time.After(lateDecisionGrace)
				continue
			}
			m.d.Audit.Record(wctx, "permission-manager", "approval.expired", rec.ID, approval.Describe(rec))
			m.d.Events.Publish(wctx, event.Draft{Type: event.AgentPermission, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID,
				SessionID: t.SessionID, Message: t.Title + ": no answer in time — the provider's own prompt is now shown in the terminal",
				Payload: map[string]any{"expired_approval_id": rec.ID}})
			return agent.HookDecision{ApprovalID: rec.ID}, nil
		}
	}
}

// lateDecisionGrace is how long a hook whose expiry lost to a decision waits for that
// decision's signal, which follows its write at once. It stays well inside the 15 s the
// provider hooks get beyond the approval timeout.
var lateDecisionGrace = 2 * time.Second // var: tests shorten it

// hookGone handles a permission hook that went away while waiting: the agent killed it after
// the user answered No or interrupted in the terminal. Claude then waits at its prompt
// (verified with Claude Code only, so other providers keep their status).
func (m *Manager) hookGone(ctx context.Context, t domain.Task, rec domain.ApprovalRequest) {
	if m.d.Approvals.AnsweredElsewhere(ctx, rec.ID, "the agent stopped waiting (answered in the terminal)") {
		m.announceAnsweredInTerminal(ctx, t, rec)
	}
	if t.Provider == "claude" && t.Mode == agent.ModeInteractive && !m.d.Approvals.PendingForTask(ctx, t.ID) {
		m.setStatusIf(ctx, t.ID, domain.StatusWaitingForInput, "prompt answered or interrupted in the terminal", domain.StatusWaitingForApproval)
	}
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
