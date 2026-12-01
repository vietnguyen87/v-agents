//go:build realagent

// Real Claude Code integration check. It contacts Anthropic through the locally
// installed and logged-in `claude` CLI, so it only runs when asked for:
//
//	go test -tags realagent -run RealClaude -v ./tests/
package tests

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"personal-ai-workspace/apps/mobile"
	"personal-ai-workspace/internal/selftest"
	"personal-ai-workspace/internal/storage"
)

func TestRealClaudeApprovalAndUsage(t *testing.T) {
	if _, err := exec.LookPath("claude"); err != nil {
		t.Skip("claude CLI not installed")
	}
	exe := buildHostd(t)
	// "manual" makes Claude ask before running commands even if the user's own
	// settings auto-approve them, so the approval path is exercised.
	sb, err := selftest.NewSandboxWith(exe, "realagent", mobile.FS(), selftest.Options{ClaudePermissionMode: "manual"})
	if err != nil {
		t.Fatal(err)
	}
	defer sb.Close()

	// 1. Interactive session: a Bash call must surface as a structured approval,
	//    and approving it from the API must let Claude run the command.
	task, err := sb.CreateTaskFor("claude", "Hook check", "Use the Bash tool to run exactly this command: touch hook-check.txt\nThen reply DONE. Do nothing else.", "testing", "interactive")
	if err != nil {
		t.Fatal(err)
	}
	var approvalID string
	deadline := time.Now().Add(150 * time.Second)
	for time.Now().Before(deadline) && approvalID == "" {
		var out struct {
			Output string `json:"output"`
		}
		sb.API("GET", "/api/v1/sessions/"+task.SessionID+"/output?lines=80", nil, &out)
		low := strings.ToLower(out.Output)
		if strings.Contains(low, "yes, i trust this folder") {
			// First run in a new directory: answer Claude's workspace-trust prompt through
			// the terminal API exactly as a user would on the Terminal tab (Down, Enter).
			sb.API("POST", "/api/v1/sessions/"+task.SessionID+"/input", map[string]any{"keys": []string{"Down", "Enter"}}, nil)
			time.Sleep(2 * time.Second)
		}
		var list struct {
			Approvals []storage.ApprovalRequest `json:"approvals"`
		}
		sb.API("GET", "/api/v1/approvals?status=pending&task_id="+task.ID, nil, &list)
		if len(list.Approvals) > 0 {
			approvalID = list.Approvals[0].ID
			t.Logf("approval request: %s %q risk=%s", list.Approvals[0].Action, list.Approvals[0].Target, list.Approvals[0].RiskLevel)
		}
		time.Sleep(time.Second)
	}
	if approvalID == "" {
		var out struct {
			Output string `json:"output"`
		}
		sb.API("GET", "/api/v1/sessions/"+task.SessionID+"/output?lines=60", nil, &out)
		t.Fatalf("no structured approval request arrived; terminal shows:\n%s", out.Output)
	}
	if _, err := sb.API("POST", "/api/v1/approvals/"+approvalID+"/approve", map[string]string{"task_id": task.ID}, nil); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(sb.Repo, "hook-check.txt")
	for i := 0; i < 90 && !exists(file); i++ {
		time.Sleep(time.Second)
	}
	if !exists(file) {
		t.Fatal("Claude did not run the approved command")
	}
	t.Log("approved command executed by Claude Code")
	// The Stop hook should move the interactive task to WAITING_FOR_INPUT.
	if w, err := sb.WaitStatus(task.ID, 60*time.Second, storage.StatusWaitingForInput); err != nil {
		t.Errorf("Stop hook not observed: %v", err)
	} else {
		t.Logf("task now %s (provider session %s)", w.Status, w.ProviderSessionID)
	}
	sb.API("POST", "/api/v1/tasks/"+task.ID+"/cancel", nil, nil)

	// 2. Headless run: completes on its own and reports usage with cost.
	h, err := sb.CreateTaskFor("claude", "Usage check", "Reply with exactly the word OK and nothing else. Do not use any tools.", "research", "headless")
	if err != nil {
		t.Fatal(err)
	}
	h, err = sb.WaitStatus(h.ID, 120*time.Second, storage.StatusCompleted, storage.StatusFailed)
	if err != nil || h.Status != storage.StatusCompleted {
		t.Fatalf("headless task: %v %s", err, h.StatusReason)
	}
	var d struct {
		Usage []storage.AgentUsage `json:"usage"`
	}
	sb.API("GET", "/api/v1/tasks/"+h.ID, nil, &d)
	if len(d.Usage) == 0 || d.Usage[0].OutputTokens == 0 || d.Usage[0].CostUSD == nil {
		t.Fatalf("no provider-reported usage recorded: %+v", d.Usage)
	}
	t.Logf("headless usage: %d in / %d out tokens, $%.5f (%s)", d.Usage[0].InputTokens, d.Usage[0].OutputTokens, *d.Usage[0].CostUSD, d.Usage[0].Source)
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }
