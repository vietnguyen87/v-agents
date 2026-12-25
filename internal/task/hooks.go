package task

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/security"
)

// HookHandler reacts to provider hook events: status changes, permission requests the
// hook waits on, startup prompts ending, and the checks agents run.
type HookHandler struct {
	*shared
	rolloutMu      sync.Mutex       // serialises transcript command reads
	rolloutOffsets map[string]int64 // "taskID|transcript path" -> offset read so far (under rolloutMu)
}

// HandleHook processes one provider hook event. For permission requests it blocks
// until the user decides, the request expires, the task ends, or ctx ends (the hook
// process went away: the agent stopped waiting for it).
func (h *HookHandler) HandleHook(ctx context.Context, provider, hookEvent, taskID, token string, body []byte) (agent.HookDecision, error) {
	// ctx ends when the hook process goes away; what the hook already reported is still
	// recorded, so store work runs on wctx.
	wctx := context.WithoutCancel(ctx)
	t, err := h.Get(wctx, taskID)
	if err != nil {
		return agent.HookDecision{}, err
	}
	if t.HookTokenHash == "" || !security.EqualHash(t.HookTokenHash, security.HashSecret(token)) || t.Provider != provider {
		return agent.HookDecision{}, ErrHookUnauthorized
	}
	// The status line refreshes every few seconds and only reports plan limits: it is not
	// task activity (no touch, no hooked flag, no event), or it would hide the quiet alert.
	if hookEvent == "StatusLine" {
		return agent.HookDecision{}, h.onStatusLine(wctx, provider, body)
	}
	var p map[string]any
	if len(body) > 0 {
		if err := json.Unmarshal(body, &p); err != nil {
			return agent.HookDecision{}, fmt.Errorf("hook payload is not JSON: %w", err)
		}
	}
	// A hook means the agent is past its startup screens.
	h.hooked.Store(t.SessionID, true)
	h.clearStartupPrompt(wctx, t.ID, t.SessionID)
	if tp := agent.Str(p, "transcript_path"); tp != "" {
		h.transcripts.Store(t.ID, tp)
	}
	if err := h.d.Tasks.Touch(wctx, t.ID, h.d.Now()); err != nil {
		h.d.Log.Warn("recording task activity failed", "task", t.ID, "err", err)
	}

	// Any event may carry the session id: SessionStart can be lost (e.g. it arrives before the
	// launch has stored the hook token), and Codex only reports its id through hooks.
	if sid := agent.Str(p, "session_id"); sid != "" && t.ProviderSessionID == "" {
		if err := h.d.Tasks.SetProviderSessionID(wctx, t.ID, sid); err != nil {
			h.d.Log.Warn("recording the provider session id failed", "task", t.ID, "err", err)
		}
	}
	switch hookEvent {
	case "SessionStart":
		// handled above (session id)
	case "PostToolUse":
		h.closeAnsweredInTerminal(wctx, t, p)
		h.setStatusIf(wctx, t.ID, domain.StatusRunning, "agent is working", domain.StatusWaitingForInput, domain.StatusWaitingForApproval)
		h.observeCommands(wctx, t, hookEvent, p)
	case "PostToolUseFailure":
		h.closeAnsweredInTerminal(wctx, t, p)
		if interrupt, _ := p["is_interrupt"].(bool); interrupt && t.Provider == "claude" && t.Mode == agent.ModeInteractive &&
			!h.d.Approvals.PendingForTask(wctx, t.ID) {
			// Interrupted in the terminal: Claude waits at its prompt, as after hookGone.
			h.setStatusIf(wctx, t.ID, domain.StatusWaitingForInput, "tool interrupted in the terminal", domain.StatusRunning, domain.StatusWaitingForApproval)
		} else {
			h.setStatusIf(wctx, t.ID, domain.StatusRunning, "agent is working", domain.StatusWaitingForInput, domain.StatusWaitingForApproval)
		}
		h.observeCommands(wctx, t, hookEvent, p)
	case "UserPromptSubmit":
		h.setStatusIf(wctx, t.ID, domain.StatusRunning, "agent is working", domain.StatusWaitingForInput, domain.StatusWaitingForApproval)
	case "Notification":
		h.onNotification(wctx, t, p)
	case "Stop":
		h.observeCommands(wctx, t, hookEvent, p) // before onStop, so the phone redraws once with the checks
		h.onStop(wctx, t, p)
	case "StopFailure":
		h.recordStopFailure(wctx, t, p)
	case "SessionEnd":
		if s, err := h.Session(wctx, t.SessionID); err == nil {
			h.collectUsage(wctx, t, s)
		}
	case "PermissionRequest":
		return h.onPermission(ctx, t, p)
	default:
		return agent.HookDecision{}, fmt.Errorf("unsupported hook event %q", hookEvent)
	}
	return agent.HookDecision{}, nil
}

func (h *HookHandler) onStop(ctx context.Context, t domain.Task, p map[string]any) {
	if s, err := h.Session(ctx, t.SessionID); err == nil {
		h.collectUsage(ctx, t, s)
	}
	if t.Mode != agent.ModeInteractive {
		return // headless runs finish when the process exits
	}
	// Stop means the turn is over, whatever the status says. Codex can end its turn while its
	// own approval request is still open; that approval stays answerable on the phone, but the
	// task must not keep showing "needs approval" once it expires and nothing is left to answer.
	h.announceIf(ctx, t.ID, domain.StatusWaitingForInput, "agent finished its turn",
		&event.Draft{Type: event.AgentWaitingInput, Source: t.Provider, TaskID: t.ID, SessionID: t.SessionID,
			Message: t.Title + ": agent finished its turn and is waiting for your input", Payload: lastMessagePayload(p)},
		domain.StatusRunning, domain.StatusWaitingForApproval)
}

// stopFailureRawMax caps, in characters, the StopFailure payload kept with its event.
const stopFailureRawMax = 4000

// recordStopFailure stores a StopFailure hook as an event and nothing else, to learn how
// often turns end on an API error before anything acts on it. Claude Code 2.1.334 sends
// "error" (rate_limit, authentication_failed, …) and the error text as
// "last_assistant_message", and no Stop follows, so the task stays RUNNING. The payload is
// kept redacted, capped and without paths, in case other errors carry more fields.
func (h *HookHandler) recordStopFailure(ctx context.Context, t domain.Task, p map[string]any) {
	keys := make([]string, 0, len(p))
	kept := make(map[string]any, len(p))
	for k, v := range p {
		keys = append(keys, k)
		if k != "cwd" && !strings.HasSuffix(k, "_path") && !strings.HasSuffix(k, "_dir") { // paths stay on the host
			kept[k] = v
		}
	}
	sort.Strings(keys)
	b, _ := json.Marshal(kept)
	raw := security.Redact(string(b))
	if r := []rune(raw); len(r) > stopFailureRawMax {
		raw = string(r[:stopFailureRawMax])
	}
	// Info severity: a warning would show a toast in the open app, and this is only a record.
	if _, err := h.d.Events.Publish(ctx, event.Draft{Type: event.AgentStopFailure, Source: t.Provider, Severity: event.SevInfo,
		TaskID: t.ID, SessionID: t.SessionID, Message: t.Title + ": turn ended on an API error",
		Payload: map[string]any{"keys": keys, "raw": raw}}); err != nil {
		h.d.Log.Warn("recording a StopFailure hook failed", "task", t.ID, "err", err)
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

func (h *HookHandler) onNotification(ctx context.Context, t domain.Task, p map[string]any) {
	msg := agent.Str(p, "message")
	kind := agent.Str(p, "notification_type")
	permission := kind == "permission_prompt" || (kind == "" && strings.Contains(strings.ToLower(msg), "permission"))
	if permission {
		if h.d.Approvals.PendingForTask(ctx, t.ID) {
			return // already announced with approve/reject actions
		}
		h.announceIf(ctx, t.ID, domain.StatusWaitingForApproval, "provider prompt shown in terminal",
			&event.Draft{Type: event.AgentPermission, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID,
				SessionID: t.SessionID, Message: t.Title + ": " + nonEmpty(msg, "agent needs permission") + " — answer in the terminal"},
			domain.StatusRunning, domain.StatusWaitingForInput)
		return
	}
	h.announceIf(ctx, t.ID, domain.StatusWaitingForInput, "agent is waiting for input",
		&event.Draft{Type: event.AgentWaitingInput, Source: t.Provider, TaskID: t.ID, SessionID: t.SessionID,
			Message: t.Title + ": " + nonEmpty(msg, "agent is waiting for your input")},
		domain.StatusRunning)
}

// closeAnsweredInTerminal closes a pending approval for the tool call that just ran: the
// agent shows its own prompt while the hook waits, and the user answered it there first.
func (h *HookHandler) closeAnsweredInTerminal(ctx context.Context, t domain.Task, p map[string]any) {
	tool := agent.Str(p, "tool_name")
	if tool == "" {
		return
	}
	for _, rec := range h.d.Approvals.CloseAnswered(ctx, t.ID, tool, approval.TargetFor(tool, agent.Obj(p, "tool_input")), "answered in the terminal") {
		h.announceAnsweredInTerminal(ctx, t, rec)
	}
}

func (h *HookHandler) announceAnsweredInTerminal(ctx context.Context, t domain.Task, rec domain.ApprovalRequest) {
	h.d.Audit.Record(ctx, "user", "approval.answered_in_terminal", rec.ID, approval.Describe(rec))
	h.d.Events.Publish(ctx, event.Draft{Type: event.ApprovalDecided, Source: "permission-manager", TaskID: t.ID, SessionID: t.SessionID,
		Message: fmt.Sprintf("%s: %s answered in the terminal", t.Title, rec.Action),
		Payload: map[string]any{"approval_id": rec.ID, "decision": string(domain.ApprovalAnswered)}})
}

// onPermission waits on ctx (the hook's request); store work runs on wctx, which outlives it.
func (h *HookHandler) onPermission(ctx context.Context, t domain.Task, p map[string]any) (agent.HookDecision, error) {
	wctx := context.WithoutCancel(ctx)
	tool := nonEmpty(agent.Str(p, "tool_name"), "tool")
	input := agent.Obj(p, "tool_input")
	rec, wait, err := h.d.Approvals.Create(wctx, approval.Request{TaskID: t.ID, SessionID: t.SessionID, Provider: t.Provider,
		Action: tool, ToolInput: input, Reason: agent.Str(input, "description")})
	if err != nil {
		return agent.HookDecision{}, err
	}
	defer h.d.Approvals.Release(rec.ID) // nobody listens once this returns
	sev := event.SevWarning
	if rec.RiskLevel == "high" {
		sev = event.SevCritical
	}
	h.announce(wctx, t.ID, domain.StatusWaitingForApproval, "waiting for approval of "+tool,
		event.Draft{Type: event.AgentPermission, Source: t.Provider, Severity: sev, TaskID: t.ID, SessionID: t.SessionID,
			Message: t.Title + ": " + approval.Describe(rec),
			Payload: map[string]any{"approval_id": rec.ID, "action": rec.Action, "target": rec.Target, "risk_level": rec.RiskLevel, "expires_at": rec.ExpiresAt}},
		domain.StatusRunning, domain.StatusWaitingForInput)

	timer := time.NewTimer(rec.ExpiresAt.Sub(h.d.Now()))
	defer timer.Stop()
	expiry := timer.C
	late := false // Expire lost at the deadline; waiting for the winner's signal
	for {
		select {
		case d, ok := <-wait:
			if ctx.Err() != nil {
				// The hook went away as the decision arrived: nobody reads it.
				h.hookGone(wctx, t, rec)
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
			h.setStatusIf(wctx, t.ID, domain.StatusRunning, "approval "+verdict+" delivered to provider", domain.StatusWaitingForApproval)
			h.d.Audit.Record(wctx, "user", "approval."+verdict, rec.ID, approval.Describe(rec))
			h.d.Events.Publish(wctx, event.Draft{Type: event.ApprovalDecided, Source: "permission-manager", TaskID: t.ID, SessionID: t.SessionID,
				Message: fmt.Sprintf("%s: %s %s (delivered to %s)", t.Title, verdict, rec.Action, t.Provider),
				Payload: map[string]any{"approval_id": rec.ID, "decision": verdict}})
			return out, nil
		case <-ctx.Done():
			h.hookGone(wctx, t, rec)
			return agent.HookDecision{ApprovalID: rec.ID}, ctx.Err()
		case <-expiry:
			if late {
				// No signal came (the expiry write failed, or the row was closed without
				// one): give no answer, so the provider's own prompt shows.
				return agent.HookDecision{ApprovalID: rec.ID}, nil
			}
			if !h.d.Approvals.Expire(wctx, rec.ID, "no answer before timeout") {
				// A decision closed the request at the deadline and signals wait right
				// after its write: deliver it instead of dropping it.
				late, expiry = true, time.After(lateDecisionGrace)
				continue
			}
			h.d.Audit.Record(wctx, "permission-manager", "approval.expired", rec.ID, approval.Describe(rec))
			h.d.Events.Publish(wctx, event.Draft{Type: event.AgentPermission, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID,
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
func (h *HookHandler) hookGone(ctx context.Context, t domain.Task, rec domain.ApprovalRequest) {
	if h.d.Approvals.AnsweredElsewhere(ctx, rec.ID, "the agent stopped waiting (answered in the terminal)") {
		h.announceAnsweredInTerminal(ctx, t, rec)
	}
	if t.Provider == "claude" && t.Mode == agent.ModeInteractive && !h.d.Approvals.PendingForTask(ctx, t.ID) {
		h.setStatusIf(ctx, t.ID, domain.StatusWaitingForInput, "prompt answered or interrupted in the terminal", domain.StatusWaitingForApproval)
	}
}

// statusLineWindows are the plan-limit windows of Claude's status line (Claude Code 2.1.334)
// and their lengths in minutes.
var statusLineWindows = []struct {
	name    string
	minutes int
}{{"five_hour", 300}, {"seven_day", 10080}}

// onStatusLine stores the plan limits `hostd statusline` sent: {"five_hour": {"used_percentage",
// "resets_at"}, "seven_day": {…}}. A window missing or without both numbers is no reading.
func (h *HookHandler) onStatusLine(ctx context.Context, provider string, body []byte) error {
	var in map[string]*struct {
		Used   *float64 `json:"used_percentage"`
		Resets int64    `json:"resets_at"`
	}
	if err := json.Unmarshal(body, &in); err != nil {
		return fmt.Errorf("status line payload is not JSON: %w", err)
	}
	now := h.d.Now()
	var limits []agent.Limit
	for _, w := range statusLineWindows {
		x := in[w.name]
		if x == nil || x.Used == nil || x.Resets <= 0 {
			continue
		}
		limits = append(limits, agent.Limit{Window: w.name, UsedPercent: *x.Used, WindowMinutes: w.minutes,
			ResetsAt: time.Unix(x.Resets, 0).UTC(), ObservedAt: now})
	}
	// The line refreshes every few seconds: a failed write is logged quietly, not answered
	// with an error that the API would log as a warning each time.
	if err := h.d.Usage.RecordLimits(ctx, provider, limits); err != nil {
		h.d.Log.Debug("storing status line limits failed", "provider", provider, "err", err)
	}
	return nil
}
