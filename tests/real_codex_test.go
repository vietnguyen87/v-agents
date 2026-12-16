//go:build realagent

// Real Codex CLI integration check. It contacts OpenAI through the locally installed
// and logged-in `codex` CLI, so it only runs when asked for:
//
//	go test -tags realagent -run RealCodex -v ./tests/
//
// Side effect: the test answers Codex's "Hooks need review" prompt for the test build of
// hostd. Codex keys hook trust by event, not by command, so the next Codex task started
// by your own hostd asks for hook review once more.
package tests

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/apps/mobile"
	"github.com/vietnguyen87/v-agents/internal/api"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/selftest"
)

func TestRealCodexHooksAndApproval(t *testing.T) {
	if _, err := exec.LookPath("codex"); err != nil {
		t.Skip("codex CLI not installed")
	}
	exe := buildHostd(t)
	sb, err := selftest.NewSandboxWith(exe, "realagent", mobile.FS(), selftest.Options{CodexApprovalPolicy: "on-request"})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()

	output := func(id string) string {
		var out struct {
			Output string `json:"output"`
		}
		sb.API("GET", "/api/v1/sessions/"+id+"/output?lines=80", nil, &out)
		return out.Output
	}

	// 1. Interactive session: an escalated command must surface as a structured approval,
	//    and approving it from the API must let Codex run the command. The file name is new
	//    on every run, so an "always allow" rule Codex stored earlier can never match it.
	check := fmt.Sprintf("hook-check-%d.txt", time.Now().UnixNano())
	task, err := sb.CreateTaskFor("codex", "Hook check",
		"Run exactly this shell command, requesting escalated permissions (outside the sandbox) so that I am asked to approve it: touch "+check+"\nThen reply DONE. Do nothing else.",
		"testing", "interactive")
	if err != nil {
		t.Fatal(err)
	}
	var approvalID string
	// Each startup prompt is answered once. The output includes scrollback, so its text is
	// still there when Codex's own approval dialog opens; answering it again would press
	// Down, Enter on that dialog and pick "don't ask again", which Codex stores in
	// ~/.codex/rules/default.rules.
	trusted, hooksReviewed := false, false
	// Generous: Codex retries rate-limited model requests with long backoffs.
	deadline := time.Now().Add(6 * time.Minute)
	for time.Now().Before(deadline) && approvalID == "" {
		low := strings.ToLower(output(task.SessionID))
		switch {
		case !trusted && strings.Contains(low, "trust this folder?"):
			trusted = true
			// New directory: answer Codex's folder-trust prompt as a user would ("Trust and continue").
			sb.API("POST", "/api/v1/sessions/"+task.SessionID+"/input", map[string]any{"keys": []string{"Enter"}}, nil)
			time.Sleep(3 * time.Second)
		case !hooksReviewed && strings.Contains(low, "hooks need review"):
			hooksReviewed = true
			// First launch with these hooks: "Trust all and continue" (Down, Enter).
			sb.API("POST", "/api/v1/sessions/"+task.SessionID+"/input", map[string]any{"keys": []string{"Down", "Enter"}}, nil)
			time.Sleep(3 * time.Second)
		}
		var list struct {
			Approvals []api.ApprovalDTO `json:"approvals"`
		}
		sb.API("GET", "/api/v1/approvals?status=pending&task_id="+task.ID, nil, &list)
		if len(list.Approvals) > 0 {
			approvalID = list.Approvals[0].ID
			t.Logf("approval request: %s %q risk=%s", list.Approvals[0].Action, list.Approvals[0].Target, list.Approvals[0].RiskLevel)
		}
		time.Sleep(time.Second)
	}
	if approvalID == "" {
		t.Fatalf("no structured approval request arrived; terminal shows:\n%s", output(task.SessionID))
	}
	if w, _ := sb.WaitStatus(task.ID, 5*time.Second, domain.StatusWaitingForApproval); w.Status != domain.StatusWaitingForApproval {
		t.Errorf("task status during approval = %s, want WAITING_FOR_APPROVAL", w.Status)
	}
	if _, err := sb.API("POST", "/api/v1/approvals/"+approvalID+"/approve", map[string]string{"task_id": task.ID}, nil); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(sb.Repo, check)
	for i := 0; i < 180 && !exists(file); i++ {
		time.Sleep(time.Second)
	}
	if !exists(file) {
		t.Fatalf("Codex did not run the approved command; terminal shows:\n%s", output(task.SessionID))
	}
	t.Log("approved command executed by Codex")

	// 2. The Stop hook moves the interactive task to WAITING_FOR_INPUT; SessionStart records the session id.
	w, err := sb.WaitStatus(task.ID, 5*time.Minute, domain.StatusWaitingForInput)
	if err != nil {
		t.Fatalf("Stop hook not observed: %v; terminal shows:\n%s", err, output(task.SessionID))
	}
	if w.ProviderSessionID == "" {
		t.Error("SessionStart hook did not record the Codex session id")
	}
	t.Logf("task now %s (provider session %s)", w.Status, w.ProviderSessionID)

	// 3. A new prompt typed in the terminal moves the task back to RUNNING (UserPromptSubmit).
	sb.API("POST", "/api/v1/sessions/"+task.SessionID+"/input", map[string]any{"text": "Reply with exactly OK. Do not run any command.", "keys": []string{"Enter"}}, nil)
	if _, err := sb.WaitStatus(task.ID, 60*time.Second, domain.StatusRunning); err != nil {
		t.Errorf("UserPromptSubmit hook not observed: %v", err)
	}
	if _, err := sb.WaitStatus(task.ID, 5*time.Minute, domain.StatusWaitingForInput); err != nil {
		t.Errorf("second turn did not end: %v", err)
	}
	sb.API("POST", "/api/v1/tasks/"+task.ID+"/cancel", nil, nil)

	// 4. Headless run: completes on its own, hooks run (session id recorded) and usage is reported.
	h, err := sb.CreateTaskFor("codex", "Usage check", "Reply with exactly the word OK and nothing else. Do not run any command.", "research", "headless")
	if err != nil {
		t.Fatal(err)
	}
	h, err = sb.WaitStatus(h.ID, 5*time.Minute, domain.StatusCompleted, domain.StatusFailed)
	if err != nil || h.Status != domain.StatusCompleted {
		t.Fatalf("headless task: %v %s", err, h.StatusReason)
	}
	var d struct {
		Task  api.TaskDTO         `json:"task"`
		Usage []api.AgentUsageDTO `json:"usage"`
	}
	sb.API("GET", "/api/v1/tasks/"+h.ID, nil, &d)
	if len(d.Usage) == 0 || d.Usage[0].OutputTokens == 0 {
		t.Fatalf("no provider-reported usage recorded: %+v", d.Usage)
	}
	t.Logf("headless usage: %d in / %d out tokens (%s); provider session %s", d.Usage[0].InputTokens, d.Usage[0].OutputTokens, d.Usage[0].Source, d.Task.ProviderSessionID)
}
