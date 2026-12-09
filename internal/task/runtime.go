package task

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"personal-ai-workspace/internal/agent"
	"personal-ai-workspace/internal/agent/hookclient"
	"personal-ai-workspace/internal/approval"
	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/storage"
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
			m.Poll()
		}
	}
}

// Poll checks every active task's session once.
func (m *Manager) Poll() {
	tasks, err := m.List(ListFilter{ActiveOnly: true, IncludeArchived: true, Limit: 500})
	if err != nil {
		return
	}
	for _, t := range tasks {
		if !t.Status.Active() {
			continue
		}
		if m.checkSession(t.ID, false) == "alive" {
			m.watchStartupPrompt(t.ID)
		}
	}
	m.schedule()
}

// startupPromptWindow bounds how long after launch the screen is checked for a startup
// prompt, so later agent output that merely quotes a prompt's text is not mistaken for one.
const startupPromptWindow = 2 * time.Minute

// watchStartupPrompt covers the gap before the first hook: a provider startup screen (such
// as Codex's hook or folder trust question) waits for the user while no hook can report
// it. It moves the task to WAITING_FOR_APPROVAL with an Inbox item and alert, and back to
// RUNNING once the screen is gone. The first hook ends the watch (see HandleHook).
func (m *Manager) watchStartupPrompt(taskID string) {
	t, err := m.Get(taskID)
	if err != nil || t.Mode != agent.ModeInteractive || t.SessionID == "" {
		return
	}
	if _, hooked := m.hooked.Load(t.SessionID); hooked {
		return
	}
	prov, err := m.reg.Get(t.Provider)
	if err != nil {
		return
	}
	det, ok := prov.(agent.PromptDetector)
	if !ok {
		return
	}
	s, err := m.Session(t.SessionID)
	if err != nil {
		return
	}
	announced, _ := m.prompts.Load(s.ID)
	if announced == nil && time.Since(s.CreatedAt) > startupPromptWindow {
		return
	}
	screen, err := m.tmux.Capture(s.TmuxSession, 0, false)
	if err != nil {
		return
	}
	p, found := det.DetectPrompt(screen)
	switch {
	case found && p.Kind != announced:
		m.prompts.Store(s.ID, p.Kind)
		m.setStatusIf(t.ID, storage.StatusWaitingForApproval, "waiting at a terminal prompt: "+p.Label,
			storage.StatusRunning, storage.StatusWaitingForInput)
		m.bus.Publish(context.Background(), event.Draft{Type: event.AgentPermission, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID,
			SessionID: s.ID, Message: t.Title + ": " + p.Label + " — answer it in the Terminal tab",
			Payload: map[string]any{"terminal_prompt": p.Kind, "prompt_label": p.Label}})
	case !found && announced != nil:
		m.clearStartupPrompt(t.ID, s.ID)
	}
}

// clearStartupPrompt ends an announced startup prompt wait for the session.
func (m *Manager) clearStartupPrompt(taskID, sessionID string) {
	if _, ok := m.prompts.LoadAndDelete(sessionID); ok {
		m.setStatusIf(taskID, storage.StatusRunning, "terminal prompt answered", storage.StatusWaitingForApproval)
	}
}

// checkSession reconciles one task with its tmux session. afterRestart changes the
// wording used when the session is missing.
func (m *Manager) checkSession(taskID string, afterRestart bool) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.Get(taskID)
	if err != nil || !t.Status.Active() {
		return "skipped"
	}
	s, err := m.Session(t.SessionID)
	if err != nil {
		m.lostLocked(&t, nil, "no session record", afterRestart)
		return "lost"
	}
	st, err := m.tmux.State(s.TmuxSession)
	if err != nil {
		m.log.Warn("tmux state check failed", "session", s.TmuxSession, "err", err)
		return "unknown"
	}
	switch {
	case !st.Exists:
		m.lostLocked(&t, &s, "terminal session "+s.TmuxSession+" no longer exists", afterRestart)
		return "lost"
	case st.Dead:
		m.finishLocked(&t, &s, st.ExitStatus)
		return "finished"
	default:
		return "alive"
	}
}

func (m *Manager) lostLocked(t *storage.Task, s *storage.AgentSession, why string, afterRestart bool) {
	reason := "agent session lost: " + why
	if afterRestart {
		reason = "unrecoverable after daemon restart: " + why
	}
	if s != nil {
		m.db.Model(s).Updates(map[string]any{"state": storage.SessionLost, "ended_at": time.Now().UTC(), "updated_at": time.Now().UTC()})
		m.bus.Publish(context.Background(), event.Draft{Type: event.SessionDisconnected, Source: "session-manager", Severity: event.SevWarning,
			TaskID: t.ID, SessionID: s.ID, Message: fmt.Sprintf("%s: terminal session %s disappeared", t.Title, s.TmuxSession)})
	}
	m.transitionLocked(t, storage.StatusFailed, reason, nil)
	m.approvals.CancelForTask(context.Background(), t.ID, "agent session lost")
	m.bus.Publish(context.Background(), event.Draft{Type: event.AgentFailed, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID,
		SessionID: t.SessionID, Message: fmt.Sprintf("%s failed: %s", t.Title, reason)})
}

// finishLocked records an exited agent process and collects provider usage.
func (m *Manager) finishLocked(t *storage.Task, s *storage.AgentSession, code int) {
	m.db.Model(s).Updates(map[string]any{"state": storage.SessionExited, "updated_at": time.Now().UTC()})
	m.collectUsage(*t, *s)
	extra := map[string]any{"exit_code": code}
	if t.ProviderSessionID == "" {
		if p, err := m.reg.Get(t.Provider); err == nil {
			if f, ok := p.(interface{ SessionIDFromLog(string) string }); ok {
				if id := f.SessionIDFromLog(jsonLogPath(*s)); id != "" {
					extra["provider_session_id"] = id
					m.db.Model(s).Update("provider_session_id", id)
				}
			}
		}
	}
	m.approvals.CancelForTask(context.Background(), t.ID, "agent exited")
	if code == 0 {
		m.transitionLocked(t, storage.StatusCompleted, "agent exited normally", extra)
		m.bus.Publish(context.Background(), event.Draft{Type: event.AgentCompleted, Source: t.Provider, TaskID: t.ID, SessionID: s.ID,
			Message: t.Title + " completed", Payload: map[string]any{"exit_code": code}})
		return
	}
	m.transitionLocked(t, storage.StatusFailed, fmt.Sprintf("agent exited with code %d", code), extra)
	m.bus.Publish(context.Background(), event.Draft{Type: event.AgentFailed, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID, SessionID: s.ID,
		Message: fmt.Sprintf("%s failed (exit code %d)", t.Title, code), Payload: map[string]any{"exit_code": code}})
}

func (m *Manager) collectUsage(t storage.Task, s storage.AgentSession) {
	p, err := m.reg.Get(t.Provider)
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
	if err := m.usage.Record(context.Background(), t.ID, t.Provider, s.ID, u); err == nil {
		m.bus.Publish(context.Background(), event.Draft{Type: event.UsageUpdated, Source: t.Provider, TaskID: t.ID, SessionID: s.ID,
			Message: fmt.Sprintf("%s usage: %d in / %d out tokens", t.Title, u.InputTokens, u.OutputTokens)})
	}
}

// schedule starts queued tasks while slots are free (oldest first).
func (m *Manager) schedule() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for m.activeCount() < int64(m.opt.MaxConcurrent) {
		var t storage.Task
		if err := m.db.Where("status = ?", storage.StatusQueued).Order("created_at ASC").First(&t).Error; err != nil {
			return
		}
		if err := m.launchLocked(&t, ""); err != nil {
			m.log.Warn("queued task failed to launch", "task", t.ID, "err", err)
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
func (m *Manager) Recover() RecoveryReport {
	rep := RecoveryReport{}
	rep.ExpiredApprovals = m.approvals.ExpireAllPending(context.Background(), "daemon restarted; the provider hook is no longer waiting")
	tasks, _ := m.List(ListFilter{ActiveOnly: true, IncludeArchived: true, Limit: 500})
	for _, t := range tasks {
		if t.Status == storage.StatusQueued {
			rep.Queued++
			continue
		}
		switch m.checkSession(t.ID, true) {
		case "alive":
			rep.Reattached = append(rep.Reattached, t.ID)
		case "finished":
			rep.Finished = append(rep.Finished, t.ID)
		case "lost":
			rep.Unrecoverable = append(rep.Unrecoverable, t.ID)
		}
	}
	m.log.Info("task recovery", "reattached", len(rep.Reattached), "finished", len(rep.Finished),
		"unrecoverable", len(rep.Unrecoverable), "queued", rep.Queued, "expired_approvals", rep.ExpiredApprovals)
	return rep
}

// HandleHook processes one provider hook event. For permission requests it blocks
// until the user decides, the request expires, the task ends, or ctx ends (the hook
// process went away: the agent stopped waiting for it).
func (m *Manager) HandleHook(ctx context.Context, provider, hookEvent, taskID, token string, body []byte) (hookclient.Decision, error) {
	t, err := m.Get(taskID)
	if err != nil {
		return hookclient.Decision{}, err
	}
	if t.HookTokenHash == "" || !security.EqualHash(t.HookTokenHash, security.HashSecret(token)) || t.Provider != provider {
		return hookclient.Decision{}, ErrHookUnauthorized
	}
	var p map[string]any
	if len(body) > 0 {
		if err := json.Unmarshal(body, &p); err != nil {
			return hookclient.Decision{}, fmt.Errorf("hook payload is not JSON: %w", err)
		}
	}
	// A hook means the agent is past its startup screens.
	m.hooked.Store(t.SessionID, true)
	m.clearStartupPrompt(t.ID, t.SessionID)
	if tp := agent.Str(p, "transcript_path"); tp != "" {
		m.transcripts.Store(t.ID, tp)
	}
	m.db.Model(&storage.Task{}).Where("id = ?", t.ID).Update("last_activity_at", time.Now().UTC())

	// Any event may carry the session id: SessionStart can be lost (e.g. it arrives before the
	// launch has stored the hook token), and Codex only reports its id through hooks.
	if sid := agent.Str(p, "session_id"); sid != "" && t.ProviderSessionID == "" {
		m.db.Model(&storage.Task{}).Where("id = ?", t.ID).Update("provider_session_id", sid)
	}
	switch hookEvent {
	case "SessionStart":
		// handled above (session id)
	case "PostToolUse":
		m.closeAnsweredInTerminal(t, p)
		m.setStatusIf(t.ID, storage.StatusRunning, "agent is working", storage.StatusWaitingForInput, storage.StatusWaitingForApproval)
		m.observeCommands(t, hookEvent, p)
	case "PostToolUseFailure":
		m.closeAnsweredInTerminal(t, p)
		if interrupt, _ := p["is_interrupt"].(bool); interrupt && t.Provider == "claude" && t.Mode == agent.ModeInteractive &&
			!m.approvals.PendingForTask(context.Background(), t.ID) {
			// Interrupted in the terminal: Claude waits at its prompt, as after hookGone.
			m.setStatusIf(t.ID, storage.StatusWaitingForInput, "tool interrupted in the terminal", storage.StatusRunning, storage.StatusWaitingForApproval)
		} else {
			m.setStatusIf(t.ID, storage.StatusRunning, "agent is working", storage.StatusWaitingForInput, storage.StatusWaitingForApproval)
		}
		m.observeCommands(t, hookEvent, p)
	case "UserPromptSubmit":
		m.setStatusIf(t.ID, storage.StatusRunning, "agent is working", storage.StatusWaitingForInput, storage.StatusWaitingForApproval)
	case "Notification":
		m.onNotification(t, p)
	case "Stop":
		m.observeCommands(t, hookEvent, p) // before onStop, so the phone redraws once with the checks
		m.onStop(t, p)
	case "SessionEnd":
		if s, err := m.Session(t.SessionID); err == nil {
			m.collectUsage(t, s)
		}
	case "PermissionRequest":
		return m.onPermission(ctx, t, p)
	default:
		return hookclient.Decision{}, fmt.Errorf("unsupported hook event %q", hookEvent)
	}
	return hookclient.Decision{}, nil
}

// setStatusIf transitions to `to` only when the task is currently in one of `from`.
func (m *Manager) setStatusIf(taskID string, to storage.TaskStatus, reason string, from ...storage.TaskStatus) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.Get(taskID)
	if err != nil {
		return false
	}
	for _, f := range from {
		if t.Status == f {
			return m.transitionLocked(&t, to, reason, nil) == nil
		}
	}
	return false
}

func (m *Manager) onStop(t storage.Task, p map[string]any) {
	if s, err := m.Session(t.SessionID); err == nil {
		m.collectUsage(t, s)
	}
	if t.Mode != agent.ModeInteractive {
		return // headless runs finish when the process exits
	}
	// Stop means the turn is over, whatever the status says. Codex can end its turn while its
	// own approval request is still open; that approval stays answerable on the phone, but the
	// task must not keep showing "needs approval" once it expires and nothing is left to answer.
	if m.setStatusIf(t.ID, storage.StatusWaitingForInput, "agent finished its turn",
		storage.StatusRunning, storage.StatusWaitingForApproval) {
		m.bus.Publish(context.Background(), event.Draft{Type: event.AgentWaitingInput, Source: t.Provider, TaskID: t.ID, SessionID: t.SessionID,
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

func (m *Manager) onNotification(t storage.Task, p map[string]any) {
	msg := agent.Str(p, "message")
	kind := agent.Str(p, "notification_type")
	permission := kind == "permission_prompt" || (kind == "" && strings.Contains(strings.ToLower(msg), "permission"))
	if permission {
		if m.approvals.PendingForTask(context.Background(), t.ID) {
			return // already announced with approve/reject actions
		}
		if m.setStatusIf(t.ID, storage.StatusWaitingForApproval, "provider prompt shown in terminal", storage.StatusRunning, storage.StatusWaitingForInput) {
			m.bus.Publish(context.Background(), event.Draft{Type: event.AgentPermission, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID,
				SessionID: t.SessionID, Message: t.Title + ": " + nonEmpty(msg, "agent needs permission") + " — answer in the terminal"})
		}
		return
	}
	if m.setStatusIf(t.ID, storage.StatusWaitingForInput, "agent is waiting for input", storage.StatusRunning) {
		m.bus.Publish(context.Background(), event.Draft{Type: event.AgentWaitingInput, Source: t.Provider, TaskID: t.ID, SessionID: t.SessionID,
			Message: t.Title + ": " + nonEmpty(msg, "agent is waiting for your input")})
	}
}

// closeAnsweredInTerminal closes a pending approval for the tool call that just ran: the
// agent shows its own prompt while the hook waits, and the user answered it there first.
func (m *Manager) closeAnsweredInTerminal(t storage.Task, p map[string]any) {
	tool := agent.Str(p, "tool_name")
	if tool == "" {
		return
	}
	for _, rec := range m.approvals.CloseAnswered(context.Background(), t.ID, tool, approval.TargetFor(tool, agent.Obj(p, "tool_input")), "answered in the terminal") {
		m.announceAnsweredInTerminal(t, rec)
	}
}

func (m *Manager) announceAnsweredInTerminal(t storage.Task, rec domain.ApprovalRequest) {
	m.audit.Record(context.Background(), "user", "approval.answered_in_terminal", rec.ID, approval.Describe(rec))
	m.bus.Publish(context.Background(), event.Draft{Type: event.ApprovalDecided, Source: "permission-manager", TaskID: t.ID, SessionID: t.SessionID,
		Message: fmt.Sprintf("%s: %s answered in the terminal", t.Title, rec.Action),
		Payload: map[string]any{"approval_id": rec.ID, "decision": string(storage.ApprovalAnswered)}})
}

func (m *Manager) onPermission(ctx context.Context, t storage.Task, p map[string]any) (hookclient.Decision, error) {
	tool := nonEmpty(agent.Str(p, "tool_name"), "tool")
	input := agent.Obj(p, "tool_input")
	rec, wait, err := m.approvals.Create(context.Background(), approval.Request{TaskID: t.ID, SessionID: t.SessionID, Provider: t.Provider,
		Action: tool, ToolInput: input, Reason: agent.Str(input, "description")})
	if err != nil {
		return hookclient.Decision{}, err
	}
	defer m.approvals.Release(rec.ID) // nobody listens once this returns
	m.setStatusIf(t.ID, storage.StatusWaitingForApproval, "waiting for approval of "+tool, storage.StatusRunning, storage.StatusWaitingForInput)
	sev := event.SevWarning
	if rec.RiskLevel == "high" {
		sev = event.SevCritical
	}
	m.bus.Publish(context.Background(), event.Draft{Type: event.AgentPermission, Source: t.Provider, Severity: sev, TaskID: t.ID, SessionID: t.SessionID,
		Message: t.Title + ": " + approval.Describe(rec),
		Payload: map[string]any{"approval_id": rec.ID, "action": rec.Action, "target": rec.Target, "risk_level": rec.RiskLevel, "expires_at": rec.ExpiresAt}})

	timer := time.NewTimer(time.Until(rec.ExpiresAt))
	defer timer.Stop()
	expiry := timer.C
	late := false // Expire lost at the deadline; waiting for the winner's signal
	for {
		select {
		case d, ok := <-wait:
			if ctx.Err() != nil {
				// The hook went away as the decision arrived: nobody reads it.
				m.hookGone(t, rec)
				return hookclient.Decision{ApprovalID: rec.ID}, ctx.Err()
			}
			if !ok {
				return hookclient.Decision{Decision: "deny", Message: "Task was cancelled from the control center.", ApprovalID: rec.ID}, nil
			}
			if d.Settled {
				// Closed without an answer: answered in the terminal (closeAnsweredInTerminal
				// announced it) or expired by a decision that came too late.
				return hookclient.Decision{ApprovalID: rec.ID}, nil
			}
			verdict := "deny"
			if d.Allow {
				verdict = "allow"
			}
			out := hookclient.Decision{Decision: verdict, Message: d.Message, ApprovalID: rec.ID}
			if d.Answers != nil {
				// Claude needs the questions it asked echoed back with the answers. They come
				// from the live payload: the stored copy may be cut.
				out.UpdatedInput = map[string]any{"questions": input["questions"], "answers": d.Answers}
				verdict = string(storage.ApprovalAnswered)
			}
			m.setStatusIf(t.ID, storage.StatusRunning, "approval "+verdict+" delivered to provider", storage.StatusWaitingForApproval)
			m.audit.Record(context.Background(), "user", "approval."+verdict, rec.ID, approval.Describe(rec))
			m.bus.Publish(context.Background(), event.Draft{Type: event.ApprovalDecided, Source: "permission-manager", TaskID: t.ID, SessionID: t.SessionID,
				Message: fmt.Sprintf("%s: %s %s (delivered to %s)", t.Title, verdict, rec.Action, t.Provider),
				Payload: map[string]any{"approval_id": rec.ID, "decision": verdict}})
			return out, nil
		case <-ctx.Done():
			m.hookGone(t, rec)
			return hookclient.Decision{ApprovalID: rec.ID}, ctx.Err()
		case <-expiry:
			if late {
				// No signal came (the expiry write failed, or the row was closed without
				// one): give no answer, so the provider's own prompt shows.
				return hookclient.Decision{ApprovalID: rec.ID}, nil
			}
			if !m.approvals.Expire(context.Background(), rec.ID, "no answer before timeout") {
				// A decision closed the request at the deadline and signals wait right
				// after its write: deliver it instead of dropping it.
				late, expiry = true, time.After(lateDecisionGrace)
				continue
			}
			m.audit.Record(context.Background(), "permission-manager", "approval.expired", rec.ID, approval.Describe(rec))
			m.bus.Publish(context.Background(), event.Draft{Type: event.AgentPermission, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID,
				SessionID: t.SessionID, Message: t.Title + ": no answer in time — the provider's own prompt is now shown in the terminal",
				Payload: map[string]any{"expired_approval_id": rec.ID}})
			return hookclient.Decision{ApprovalID: rec.ID}, nil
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
func (m *Manager) hookGone(t storage.Task, rec domain.ApprovalRequest) {
	if m.approvals.AnsweredElsewhere(context.Background(), rec.ID, "the agent stopped waiting (answered in the terminal)") {
		m.announceAnsweredInTerminal(t, rec)
	}
	if t.Provider == "claude" && t.Mode == agent.ModeInteractive && !m.approvals.PendingForTask(context.Background(), t.ID) {
		m.setStatusIf(t.ID, storage.StatusWaitingForInput, "prompt answered or interrupted in the terminal", storage.StatusWaitingForApproval)
	}
}

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
