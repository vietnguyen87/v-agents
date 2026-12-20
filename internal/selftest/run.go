package selftest

import (
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent/mock"
	"github.com/vietnguyen87/v-agents/internal/api"
	"github.com/vietnguyen87/v-agents/internal/command"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/snapshot"
)

// Step is one checked behaviour.
type Step struct {
	Step   string `json:"step"`
	Passed bool   `json:"passed"`
	Detail string `json:"detail"`
}

// Report is the --self-test output file.
type Report struct {
	Version int    `json:"version"`
	Steps   []Step `json:"steps"`
	Note    string `json:"note"`
}

// ErrFailed is returned when the report was written but a step failed.
var ErrFailed = errors.New("self-test: one or more steps failed (see the report)")

// Run drives the core loop in a sandbox and writes the report to path.
func Run(path, exe, version string, web fs.FS) error {
	rep := Report{Version: 1, Note: "Sandboxed run with the built-in mock agent in a private tmux server; no AI provider was contacted."}
	add := func(name string, err error, detail string) {
		st := Step{Step: name, Passed: err == nil, Detail: detail}
		if err != nil {
			st.Detail = err.Error()
			if detail != "" {
				st.Detail = detail + ": " + err.Error()
			}
		}
		rep.Steps = append(rep.Steps, st)
	}
	sb, err := NewSandbox(exe, version, web)
	if err != nil {
		for _, n := range []string{"move", "act", "hud"} {
			add(n, err, "sandbox did not start")
		}
		return writeReport(path, rep, true)
	}
	defer sb.Close()

	d, err := stepAuth(sb)
	add("auth", err, d)
	taskID, d, err := stepMove(sb)
	add("move", err, d)
	d, err = stepAct(sb, taskID)
	add("act", err, d)
	d, err = stepApprovalReview(sb)
	add("approval_review", err, d)
	d, err = stepQuestion(sb)
	add("question", err, d)
	d, err = stepHostCheck(sb)
	add("host_check", err, d)
	d, err = stepCommands(sb, taskID)
	add("commands", err, d)
	d, err = stepEvents(sb, taskID)
	add("events", err, d)
	d, err = stepStartupPrompt(sb)
	add("startup_prompt", err, d)
	d, err = stepRestartAndDone(sb)
	add("restart_and_done", err, d)
	d, err = stepReply(sb)
	add("reply", err, d)
	d, err = stepDiff(sb)
	add("diff", err, d)
	d, err = stepWorktreeLifecycle(sb)
	add("worktree_lifecycle", err, d)
	d, err = stepStartPoint(sb)
	add("start_point", err, d)
	d, err = stepVerify(sb)
	add("verify", err, d)
	d, err = stepConcurrencyRecovery(sb)
	add("concurrency_recovery", err, d)
	d, err = stepUsageCards(sb)
	add("usage_cards", err, d)
	d, err = stepLockout(sb) // last API step: it leaves this address locked for bad tokens
	add("lockout", err, d)
	d, err = stepHUD(sb)
	add("hud", err, d)

	failed := false
	for _, s := range rep.Steps {
		failed = failed || !s.Passed
	}
	return writeReport(path, rep, failed)
}

func writeReport(path string, rep Report, failed bool) error {
	raw, _ := json.MarshalIndent(rep, "", "  ")
	if dir := filepath.Dir(path); dir != "" {
		os.MkdirAll(dir, 0o755)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		return err
	}
	if failed {
		return ErrFailed
	}
	return nil
}

func stepAuth(sb *Sandbox) (string, error) {
	code, _ := sb.Do("GET", "/api/v1/host/status", "", nil, nil)
	if code != 401 {
		return "", fmt.Errorf("unauthenticated request returned %d, want 401", code)
	}
	code, _ = sb.Do("GET", "/api/v1/host/status", "pat_wrongwrongwrongwrongwrongwrong", nil, nil)
	if code != 401 {
		return "", fmt.Errorf("wrong token returned %d, want 401", code)
	}
	if _, err := sb.API("GET", "/api/v1/host/status", nil, nil); err != nil {
		return "", err
	}
	return "no token → 401, wrong token → 401, bootstrap token → 200", nil
}

// stepMove: a task moves through its lifecycle in a real tmux session.
func stepMove(sb *Sandbox) (string, string, error) {
	t, err := sb.CreateTask("Clean build artifacts", "operations", "headless", "approve")
	if err != nil {
		return "", "", err
	}
	t, err = sb.WaitStatus(t.ID, 15*time.Second, domain.StatusWaitingForApproval)
	if err != nil {
		return t.ID, "", err
	}
	var evs struct {
		Events []api.EventDTO `json:"events"`
	}
	sb.API("GET", "/api/v1/events?type=task.status_changed&task_id="+t.ID, nil, &evs)
	path := []string{"CREATED"}
	for _, e := range evs.Events {
		var p map[string]any
		json.Unmarshal([]byte(e.Payload), &p)
		path = append(path, fmt.Sprint(p["to"]))
	}
	var live struct {
		Alive       bool   `json:"alive"`
		TmuxSession string `json:"tmux_session"`
	}
	if _, err := sb.API("GET", "/api/v1/sessions/"+t.SessionID, nil, &live); err != nil || !live.Alive {
		return t.ID, "", fmt.Errorf("agent tmux session not alive: %v", err)
	}
	return t.ID, fmt.Sprintf("task %s moved %s; agent running in tmux session %s", t.ID[:8], strings.Join(path, " → "), live.TmuxSession), nil
}

// stepAct: the user's main action — answering an approval — is validated and
// delivered to the agent, which then finishes.
func stepAct(sb *Sandbox, taskID string) (string, error) {
	if taskID == "" {
		return "", errors.New("no task from the move step")
	}
	var list struct {
		Approvals []api.ApprovalDTO `json:"approvals"`
	}
	if _, err := sb.API("GET", "/api/v1/approvals?status=pending&task_id="+taskID, nil, &list); err != nil {
		return "", err
	}
	if len(list.Approvals) != 1 {
		return "", fmt.Errorf("expected 1 pending approval, found %d", len(list.Approvals))
	}
	a := list.Approvals[0]
	if code, _ := sb.API("POST", "/api/v1/approvals/"+a.ID+"/approve", map[string]string{"task_id": "00000000-0000-0000-0000-000000000000"}, nil); code != 409 {
		return "", fmt.Errorf("mismatched approval returned %d, want 409", code)
	}
	if _, err := sb.API("POST", "/api/v1/approvals/"+a.ID+"/approve", map[string]string{"task_id": taskID}, nil); err != nil {
		return "", err
	}
	if code, _ := sb.API("POST", "/api/v1/approvals/"+a.ID+"/approve", map[string]string{"task_id": taskID}, nil); code != 409 {
		return "", fmt.Errorf("duplicate approval returned %d, want 409", code)
	}
	t, err := sb.WaitStatus(taskID, 15*time.Second, domain.StatusCompleted)
	if err != nil {
		return "", err
	}
	var out struct {
		Output string `json:"output"`
	}
	sb.API("GET", "/api/v1/sessions/"+t.SessionID+"/output?lines=200", nil, &out)
	if !strings.Contains(out.Output, "permission granted") {
		return "", errors.New("agent output does not show the approval was received")
	}
	return fmt.Sprintf("approved %q (risk %s) → agent printed “permission granted” and exited 0 → COMPLETED; mismatched and duplicate approvals rejected with 409", a.Target, a.RiskLevel), nil
}

func stepCommands(sb *Sandbox, taskID string) (string, error) {
	var in command.Intent
	if _, err := sb.API("POST", "/api/v1/commands/parse", map[string]string{"text": "danh sách task đang chạy"}, &in); err != nil {
		return "", err
	}
	if in.Command != "list_tasks" || in.Language != "vi" {
		return "", fmt.Errorf("Vietnamese request parsed as %q/%s", in.Command, in.Language)
	}
	var en command.Intent
	sb.API("POST", "/api/v1/commands/parse", map[string]string{"text": "how is the host doing?"}, &en)
	if en.Command != "host_status" {
		return "", fmt.Errorf("English request parsed as %q", en.Command)
	}
	var res command.Result
	if _, err := sb.API("POST", "/api/v1/commands/execute", map[string]any{"command": "host_status", "language": "en"}, &res); err != nil {
		return "", err
	}
	if code, _ := sb.API("POST", "/api/v1/commands/execute", map[string]any{"command": "task_status", "args": map[string]string{"task_id": "; rm -rf /"}}, nil); code != 422 {
		return "", fmt.Errorf("injection-shaped parameter returned %d, want 422", code)
	}
	var conf command.Result
	sb.API("POST", "/api/v1/commands/execute", map[string]any{"command": "cancel_task", "args": map[string]string{"task_id": taskID[:8]}}, &conf)
	if !conf.NeedsConfirmation {
		return "", errors.New("write command ran without asking for confirmation")
	}
	if code, _ := sb.API("POST", "/api/v1/commands/execute", map[string]any{"command": "cancel_task", "args": map[string]string{"task_id": taskID[:8]}, "confirm_token": "cfm_forged"}, nil); code != 412 {
		return "", fmt.Errorf("forged confirmation returned %d, want 412", code)
	}
	return "“danh sách task đang chạy” → list_tasks (vi); “how is the host doing?” → host_status; invalid parameter → 422; cancel_task asked for confirmation; forged confirmation → 412", nil
}

func stepEvents(sb *Sandbox, taskID string) (string, error) {
	_, evs, err := sb.StreamEvents(0, 1500*time.Millisecond)
	if err != nil {
		return "", err
	}
	seen := map[string]bool{}
	var last int64
	for _, e := range evs {
		if e.Seq <= last {
			return "", fmt.Errorf("events out of order at seq %d", e.Seq)
		}
		last = e.Seq
		if e.TaskID == taskID {
			seen[e.Type] = true
		}
	}
	for _, want := range []string{"agent.started", "agent.permission_requested", "approval.decided", "agent.completed"} {
		if !seen[want] {
			return "", fmt.Errorf("replayed stream is missing %s", want)
		}
	}
	// Reconnect from the cursor: only newer events, no duplicates.
	sb.API("POST", "/api/v1/commands/execute", map[string]any{"command": "doctor"}, nil) // publishes tool.completed
	_, more, err := sb.StreamEvents(last, 1200*time.Millisecond)
	if err != nil {
		return "", err
	}
	for _, e := range more {
		if e.Seq <= last {
			return "", fmt.Errorf("reconnect replayed an already-seen event (seq %d)", e.Seq)
		}
	}
	if len(more) == 0 {
		return "", errors.New("reconnect did not deliver the event published while disconnected")
	}
	var inbox struct {
		Notifications []api.NotificationDTO `json:"notifications"`
		Unread        int64                 `json:"unread"`
	}
	sb.API("GET", "/api/v1/notifications?task_id="+taskID, nil, &inbox)
	if len(inbox.Notifications) == 0 {
		return "", errors.New("no persisted notifications for the task")
	}
	return fmt.Sprintf("WebSocket replay from cursor 0 delivered %d ordered events; reconnect from cursor %d delivered %d new, 0 duplicates; %d notifications persisted for the task", len(evs), last, len(more), len(inbox.Notifications)), nil
}

// stepStartupPrompt covers an agent that waits at a startup screen before any hook runs
// (like Codex's hook or folder trust question): the task must not look RUNNING.
func stepStartupPrompt(sb *Sandbox) (string, error) {
	task, err := sb.CreateTask("Startup prompt", "testing", "interactive", "startup")
	if err != nil {
		return "", err
	}
	if task, err = sb.WaitStatus(task.ID, 10*time.Second, domain.StatusWaitingForApproval); err != nil {
		return "", err
	}
	var inbox struct {
		Notifications []api.NotificationDTO `json:"notifications"`
	}
	sb.API("GET", "/api/v1/notifications?task_id="+task.ID, nil, &inbox)
	var item *api.NotificationDTO
	for i, n := range inbox.Notifications {
		if n.Type == "agent.permission_requested" {
			item = &inbox.Notifications[i]
		}
	}
	if item == nil {
		return "", errors.New("no Inbox item for the startup prompt")
	}
	if !strings.Contains(item.Actions, "open_terminal") || strings.Contains(item.Actions, "approve") {
		return "", fmt.Errorf("startup prompt Inbox actions are %s, want Open terminal only", item.Actions)
	}
	if _, err := sb.API("POST", "/api/v1/sessions/"+task.SessionID+"/input", map[string]any{"keys": []string{"Enter"}}, nil); err != nil {
		return "", err
	}
	if _, err := sb.WaitStatus(task.ID, 20*time.Second, domain.StatusCompleted); err != nil {
		return "", err
	}
	_, evs, err := sb.StreamEvents(0, 1500*time.Millisecond)
	if err != nil {
		return "", err
	}
	answered := false
	for _, e := range evs {
		answered = answered || (e.TaskID == task.ID && e.Type == "task.status_changed" && strings.Contains(e.Payload, "terminal prompt answered"))
	}
	if !answered {
		return "", errors.New("task did not return to RUNNING when the prompt screen cleared")
	}
	return fmt.Sprintf("startup screen → WAITING_FOR_APPROVAL with Inbox item %q (Open terminal); Enter cleared it → RUNNING → COMPLETED", item.Message), nil
}

// stepRestartAndDone: a task whose agent stopped before starting a conversation is
// restarted in a new session (there is nothing to resume), and a task waiting for
// input can be marked done by the user.
func stepRestartAndDone(sb *Sandbox) (string, error) {
	t, err := sb.CreateTask("Declined startup screen", "testing", "interactive", "startup")
	if err != nil {
		return "", err
	}
	if t, err = sb.WaitStatus(t.ID, 10*time.Second, domain.StatusWaitingForApproval); err != nil {
		return "", err
	}
	if t.ProviderSessionID != "" {
		return "", fmt.Errorf("session id %q recorded before the agent sent any hook", t.ProviderSessionID)
	}
	if _, err := sb.API("POST", "/api/v1/tasks/"+t.ID+"/cancel", nil, nil); err != nil {
		return "", err
	}
	if _, err := sb.API("POST", "/api/v1/tasks/"+t.ID+"/resume", nil, &t); err != nil {
		return "", err
	}
	if !strings.Contains(t.StatusReason, "new session") {
		return "", fmt.Errorf("resume without a conversation gave %q, want a restart in a new session", t.StatusReason)
	}
	if t, err = sb.WaitStatus(t.ID, 10*time.Second, domain.StatusWaitingForApproval); err != nil {
		return "", err
	}
	if _, err := sb.API("POST", "/api/v1/sessions/"+t.SessionID+"/input", map[string]any{"keys": []string{"Enter"}}, nil); err != nil {
		return "", err
	}
	if t, err = sb.WaitStatus(t.ID, 20*time.Second, domain.StatusCompleted); err != nil {
		return "", err
	}
	if t.ProviderSessionID == "" {
		return "", errors.New("no session id recorded after the agent's hooks arrived")
	}

	idle, err := sb.CreateTask("Finished turn", "testing", "interactive", "idle")
	if err != nil {
		return "", err
	}
	if _, err = sb.WaitStatus(idle.ID, 10*time.Second, domain.StatusWaitingForInput); err != nil {
		return "", err
	}
	if _, err := sb.API("POST", "/api/v1/tasks/"+idle.ID+"/complete", nil, nil); err != nil {
		return "", err
	}
	if idle, err = sb.WaitStatus(idle.ID, 5*time.Second, domain.StatusCompleted); err != nil {
		return "", err
	}
	if code, _ := sb.API("POST", "/api/v1/tasks/"+idle.ID+"/complete", nil, nil); code != 409 {
		return "", fmt.Errorf("marking a finished task done returned %d, want 409", code)
	}
	return fmt.Sprintf("no session id before the first hook; resume after cancel → %q → COMPLETED with id %s; "+
		"WAITING_FOR_INPUT → Mark done → COMPLETED (%s), again → 409", "restarted in a new session", t.ProviderSessionID, idle.StatusReason), nil
}

// stepReply: the Inbox item of a task waiting for input carries the agent's last reply,
// and a quick reply reaches the agent; a reply once the task moved on is refused.
func stepReply(sb *Sandbox) (string, error) {
	t, err := sb.CreateTask("Quick reply", "testing", "interactive", "idle")
	if err != nil {
		return "", err
	}
	if _, err = sb.WaitStatus(t.ID, 10*time.Second, domain.StatusWaitingForInput); err != nil {
		return "", err
	}
	detail := func() (string, error) {
		var inbox struct {
			Notifications []api.NotificationDTO `json:"notifications"`
		}
		if _, err := sb.API("GET", "/api/v1/notifications?type=agent.waiting_for_input&task_id="+t.ID, nil, &inbox); err != nil {
			return "", err
		}
		if len(inbox.Notifications) == 0 {
			return "", errors.New("no waiting-for-input Inbox item")
		}
		return inbox.Notifications[0].Detail, nil // newest first
	}
	got, err := detail()
	if err != nil {
		return "", err
	}
	if got != mock.IdleQuestion {
		return "", fmt.Errorf("Inbox detail = %q, want the agent's last reply %q", got, mock.IdleQuestion)
	}
	if _, err := sb.API("POST", "/api/v1/tasks/"+t.ID+"/reply", map[string]any{"text": "go\non"}, nil); err != nil {
		return "", fmt.Errorf("reply: %w", err)
	}
	if _, err = sb.WaitStatus(t.ID, 10*time.Second, domain.StatusCompleted); err != nil {
		return "", err
	}
	if got, err = detail(); err != nil || got != "Received: go on" {
		return "", fmt.Errorf("after the reply the agent's last message is %q (%v), want %q", got, err, "Received: go on")
	}
	if code, _ := sb.API("POST", "/api/v1/tasks/"+t.ID+"/reply", map[string]any{"text": "again"}, nil); code != 409 {
		return "", fmt.Errorf("reply to a finished task returned %d, want 409", code)
	}
	return fmt.Sprintf("Inbox detail %q; reply \"go\\non\" reached the agent as one line (%q); reply after it finished → 409",
		mock.IdleQuestion, "Received: go on"), nil
}

// stepDiff: a task records where its work tree started, and the diff API lists what changed
// since then (tracked and new files), serves listed files only, and redacts secrets.
func stepDiff(sb *Sandbox) (string, error) {
	t, err := sb.CreateTask("Diff check", "testing", "interactive", "quick")
	if err != nil {
		return "", err
	}
	if t, err = sb.WaitStatus(t.ID, 15*time.Second, domain.StatusCompleted); err != nil {
		return "", err
	}
	if t.BaseCommit == "" {
		return "", errors.New("no base commit recorded at launch")
	}
	readme := filepath.Join(sb.Repo, "README.md")
	fresh := filepath.Join(sb.Repo, "diff-check.txt")
	orig, _ := os.ReadFile(readme)
	defer func() { os.WriteFile(readme, orig, 0o600); os.Remove(fresh) }()
	secret := "pat_" + strings.Repeat("s", 24)
	if err := os.WriteFile(readme, append(orig, []byte("changed by the diff check\n")...), 0o600); err != nil {
		return "", err
	}
	if err := os.WriteFile(fresh, []byte("hello\ntoken "+secret+"\n"), 0o600); err != nil {
		return "", err
	}
	var d struct {
		Isolated bool   `json:"isolated"`
		Note     string `json:"note"`
		Files    []struct {
			Path, Status         string
			Additions, Deletions int
		} `json:"files"`
	}
	if _, err := sb.API("GET", "/api/v1/tasks/"+t.ID+"/diff", nil, &d); err != nil {
		return "", err
	}
	got := map[string]string{}
	for _, f := range d.Files {
		got[f.Path] = fmt.Sprintf("%s +%d -%d", f.Status, f.Additions, f.Deletions)
	}
	if got["README.md"] != "modified +1 -0" || got["diff-check.txt"] != "untracked +2 -0" || len(got) != 2 {
		return "", fmt.Errorf("diff listed %v", got)
	}
	if d.Isolated || d.Note == "" {
		return "", errors.New("a task without a worktree must be reported as not isolated, with a note")
	}
	var p struct {
		Patch string `json:"patch"`
	}
	if _, err := sb.API("GET", "/api/v1/tasks/"+t.ID+"/diff?path=diff-check.txt", nil, &p); err != nil {
		return "", err
	}
	if !strings.Contains(p.Patch, "+hello") || strings.Contains(p.Patch, secret) || !strings.Contains(p.Patch, "[REDACTED]") {
		return "", fmt.Errorf("file patch not rendered or not redacted: %q", p.Patch)
	}
	if code, _ := sb.API("GET", "/api/v1/tasks/"+t.ID+"/diff?path=../../etc/passwd", nil, nil); code != 404 {
		return "", fmt.Errorf("a path outside the change list returned %d, want 404", code)
	}
	checks, err := stepChecks(sb)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("base %s recorded at launch; diff listed README.md (%s) and diff-check.txt (%s), "+
		"not isolated with a note; file patch redacted the token; unlisted path → 404; %s",
		t.BaseCommit[:8], got["README.md"], got["diff-check.txt"], checks), nil
}

// stepChecks: the mock reports three Bash runs through Claude-shaped hooks; /checks lists a
// pass, a fail with its output tail and a piped (unknown) run, and no Inbox item is made.
func stepChecks(sb *Sandbox) (string, error) {
	t, err := sb.CreateTask("Checks", "testing", "interactive", "checks")
	if err != nil {
		return "", err
	}
	if t, err = sb.WaitStatus(t.ID, 15*time.Second, domain.StatusWaitingForInput); err != nil {
		return "", err
	}
	// Let the agent finish, whatever the checks below find, so it frees its slot.
	defer sb.API("POST", "/api/v1/tasks/"+t.ID+"/reply", map[string]any{"text": "done"}, nil)
	var l struct {
		SessionID   string `json:"session_id"`
		SessionLive bool   `json:"session_live"`
		Checks      []struct {
			Kind, Check, Result string
			OutputTail          string `json:"output_tail"`
			ExitCode            *int   `json:"exit_code"`
			Stale               *bool  `json:"stale"`
		} `json:"checks"`
	}
	if _, err := sb.API("GET", "/api/v1/tasks/"+t.ID+"/checks", nil, &l); err != nil {
		return "", err
	}
	got := map[string]string{}
	for _, c := range l.Checks {
		code := "-"
		if c.ExitCode != nil {
			code = fmt.Sprint(*c.ExitCode)
		}
		got[c.Check] = c.Result + " " + code
		if c.Result == "fail" && !strings.Contains(c.OutputTail, "undefined: foo") {
			return "", fmt.Errorf("failed check has no output tail: %+v", c)
		}
		if c.Result != "fail" && c.OutputTail != "" {
			return "", fmt.Errorf("output kept for a %s check", c.Result)
		}
	}
	want := map[string]string{"go test ./...": "pass 0", "go build ./...": "fail 1", "go vet ./...": "unknown -"}
	if len(got) != len(want) || got["go test ./..."] != want["go test ./..."] || got["go build ./..."] != want["go build ./..."] ||
		got["go vet ./..."] != want["go vet ./..."] {
		return "", fmt.Errorf("checks listed %v, want %v", got, want)
	}
	if l.SessionID != t.SessionID || !l.SessionLive {
		return "", fmt.Errorf("session %q live=%v, want the task's live session", l.SessionID, l.SessionLive)
	}
	var inbox struct {
		Notifications []api.NotificationDTO `json:"notifications"`
	}
	sb.API("GET", "/api/v1/notifications?type=check.recorded", nil, &inbox)
	if len(inbox.Notifications) != 0 {
		return "", errors.New("check.recorded created an Inbox notification")
	}
	return fmt.Sprintf("checks: %v, no Inbox item", got), nil
}

func stepConcurrencyRecovery(sb *Sandbox) (string, error) {
	a, err := sb.CreateTask("Long job A", "testing", "interactive", "long")
	if err != nil {
		return "", err
	}
	b, err := sb.CreateTask("Long job B", "research", "interactive", "long")
	if err != nil {
		return "", err
	}
	if a, err = sb.WaitStatus(a.ID, 10*time.Second, domain.StatusRunning); err != nil {
		return "", err
	}
	if b, err = sb.WaitStatus(b.ID, 10*time.Second, domain.StatusRunning); err != nil {
		return "", err
	}
	if a.WorktreePath == "" && b.WorktreePath == "" {
		return "", errors.New("concurrent tasks on the same repository were not isolated in a worktree")
	}
	if err := sb.Restart(); err != nil {
		return "", fmt.Errorf("restart: %w", err)
	}
	for _, id := range []string{a.ID, b.ID} {
		t, err := sb.WaitStatus(id, 5*time.Second, domain.StatusRunning)
		if err != nil {
			return "", fmt.Errorf("after restart: %w", err)
		}
		var live struct {
			Alive bool `json:"alive"`
		}
		sb.API("GET", "/api/v1/sessions/"+t.SessionID, nil, &live)
		if !live.Alive {
			return "", fmt.Errorf("task %s session not alive after restart", id[:8])
		}
	}
	var sa struct {
		TmuxSession string `json:"tmux_session"`
	}
	sb.API("GET", "/api/v1/sessions/"+a.SessionID, nil, &sa)
	if err := sb.KillTmuxSession(sa.TmuxSession); err != nil {
		return "", err
	}
	lost, err := sb.WaitStatus(a.ID, 8*time.Second, domain.StatusFailed)
	if err != nil {
		return "", err
	}
	if _, err := sb.API("POST", "/api/v1/tasks/"+b.ID+"/cancel", nil, nil); err != nil {
		return "", err
	}
	if _, err := sb.WaitStatus(b.ID, 3*time.Second, domain.StatusCancelled); err != nil {
		return "", err
	}
	return fmt.Sprintf("two tasks ran at once (one isolated in worktree); after a daemon restart both were re-attached with live sessions; a vanished session was marked FAILED (%s); cancel stopped the other", lost.StatusReason), nil
}

// stepUsageCards checks GET /usage/agents: one card per agent /providers reports installed
// (mock always; Claude Code and Codex when this machine has them), in the same order, with
// the period asked for; another period is refused.
func stepUsageCards(sb *Sandbox) (string, error) {
	var provs []struct {
		Provider  string `json:"provider"`
		Available bool   `json:"available"`
	}
	if _, err := sb.API("GET", "/api/v1/providers", nil, &provs); err != nil {
		return "", err
	}
	var want []string
	for _, p := range provs {
		if p.Available {
			want = append(want, p.Provider)
		}
	}
	var cards struct {
		Period string `json:"period"`
		Since  string `json:"since"`
		Agents []struct {
			Provider string `json:"provider"`
		} `json:"agents"`
	}
	if _, err := sb.API("GET", "/api/v1/usage/agents?period=7d", nil, &cards); err != nil {
		return "", err
	}
	var got []string
	for _, a := range cards.Agents {
		got = append(got, a.Provider)
	}
	if cards.Period != "7d" || cards.Since == "" || !slices.Equal(got, want) || !slices.Contains(got, "mock") {
		return "", fmt.Errorf("usage cards: period %q since %q agents %v, want 7d with a start and %v", cards.Period, cards.Since, got, want)
	}
	if code, _ := sb.API("GET", "/api/v1/usage/agents?period=week", nil, nil); code != 400 {
		return "", fmt.Errorf("period=week: %d, want 400", code)
	}
	return fmt.Sprintf("usage cards listed for the installed agents %v in registry order (period 7d); an unknown period → 400", got), nil
}

func stepHUD(sb *Sandbox) (string, error) {
	var st map[string]any
	if _, err := sb.API("GET", "/api/v1/host/status", nil, &st); err != nil {
		return "", err
	}
	for _, k := range []string{"hostname", "last_heartbeat", "running_tasks", "active_sessions", "unread_notifications", "pending_approvals"} {
		if _, ok := st[k]; !ok {
			return "", fmt.Errorf("host status lacks %s", k)
		}
	}
	var rs struct {
		Current struct {
			MemTotal  uint64  `json:"mem_total_bytes"`
			DiskTotal uint64  `json:"disk_total_bytes"`
			CPU       float64 `json:"cpu_percent"`
		} `json:"current"`
	}
	if _, err := sb.API("GET", "/api/v1/host/resources", nil, &rs); err != nil {
		return "", err
	}
	if rs.Current.MemTotal == 0 || rs.Current.DiskTotal == 0 {
		return "", errors.New("resource monitor reported no memory/disk totals")
	}
	img := snapshot.Render(collect(sb, "self-test"))
	if !varied(img) {
		return "", errors.New("server-side dashboard image is blank")
	}
	return fmt.Sprintf("host status (heartbeat, %v running tasks, %v unread) and resources (CPU %.1f%%, memory/disk totals) served; dashboard image drawn by hostd (not the web app) is not blank", st["running_tasks"], st["unread_notifications"], rs.Current.CPU), nil
}

// varied reports whether an image has more than a handful of distinct colours.
func varied(img image.Image) bool {
	seen := map[uint32]bool{}
	b := img.Bounds()
	for y := b.Min.Y; y < b.Max.Y; y += 7 {
		for x := b.Min.X; x < b.Max.X; x += 7 {
			r, g, bl, _ := img.At(x, y).RGBA()
			seen[r>>8<<16|g>>8<<8|bl>>8] = true
			if len(seen) > 12 {
				return true
			}
		}
	}
	return false
}
