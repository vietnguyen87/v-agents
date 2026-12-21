//go:build realagent

// Real Claude Code integration check. It contacts Anthropic through the locally
// installed and logged-in `claude` CLI, so it only runs when asked for:
//
//	go test -tags realagent -run RealClaude -v ./tests/
package tests

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/apps/mobile"
	"github.com/vietnguyen87/v-agents/internal/api"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/selftest"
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
	// A new file name on every run, so no stored "always allow" rule can match it.
	check := fmt.Sprintf("hook-check-%d.txt", time.Now().UnixNano())
	task, err := sb.CreateTaskFor("claude", "Hook check", "Use the Bash tool to run exactly this command: touch "+check+"\nThen reply DONE. Do nothing else.", "testing", "interactive")
	if err != nil {
		t.Fatal(err)
	}
	req := waitForApproval(t, sb, task, 150*time.Second)
	t.Logf("approval request: %s %q risk=%s", req.Action, req.Target, req.RiskLevel)
	approvalID := req.ID
	if _, err := sb.API("POST", "/api/v1/approvals/"+approvalID+"/approve", map[string]string{"task_id": task.ID}, nil); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(sb.Repo, check)
	for i := 0; i < 90 && !exists(file); i++ {
		time.Sleep(time.Second)
	}
	if !exists(file) {
		t.Fatal("Claude did not run the approved command")
	}
	t.Log("approved command executed by Claude Code")
	// The Stop hook should move the interactive task to WAITING_FOR_INPUT.
	if w, err := sb.WaitStatus(task.ID, 60*time.Second, domain.StatusWaitingForInput); err != nil {
		t.Errorf("Stop hook not observed: %v", err)
	} else {
		t.Logf("task now %s (provider session %s)", w.Status, w.ProviderSessionID)
	}
	sb.API("POST", "/api/v1/tasks/"+task.ID+"/cancel", nil, nil)

	// 2. Agent question: Claude's AskUserQuestion surfaces as a question request, a plain
	//    approve is refused, and the phone's answer reaches Claude as the chosen option.
	q, err := sb.CreateTaskFor("claude", "Question check", "Use the AskUserQuestion tool exactly once to ask me this single-choice question: \"Which colour should the check use?\" with exactly two options, \"Red\" and \"Blue\".\nAfter I answer, reply with exactly CHOSEN: followed by the label I picked, and nothing else. Do not use any other tool.", "testing", "interactive")
	if err != nil {
		t.Fatal(err)
	}
	question := waitForApproval(t, sb, q, 150*time.Second)
	if question.Action != approval.AskUserQuestion {
		t.Fatalf("expected a question request, got action=%s target=%q", question.Action, question.Target)
	}
	if code, _ := sb.API("POST", "/api/v1/approvals/"+question.ID+"/approve", map[string]string{"task_id": q.ID}, nil); code != http.StatusConflict {
		t.Fatalf("plain approve of a question returned %d, want 409", code)
	}
	// Answer with the label as Claude wrote it; "Blue" is the second option, so a default
	// selection in Claude's own menu cannot produce it.
	text, label := pickOption(t, question.ToolInput, "blue")
	if _, err := sb.API("POST", "/api/v1/approvals/"+question.ID+"/answer", map[string]any{"task_id": q.ID, "answers": map[string]string{text: label}}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := sb.WaitStatus(q.ID, 90*time.Second, domain.StatusWaitingForInput); err != nil {
		t.Fatalf("Claude did not finish its turn after the answer: %v", err)
	}
	if reply := lastReply(t, sb, q.ID); !strings.Contains(reply, "CHOSEN: "+label) {
		t.Fatalf("Claude's reply %q does not carry the answer %q", reply, label)
	}
	var qs struct {
		Approvals []api.ApprovalDTO `json:"approvals"`
	}
	sb.API("GET", "/api/v1/approvals?task_id="+q.ID, nil, &qs)
	if len(qs.Approvals) != 1 || qs.Approvals[0].Status != domain.ApprovalAnswered {
		t.Fatalf("question request not recorded as answered: %+v", qs.Approvals)
	}
	t.Logf("question %q answered %q over the API; Claude replied with it", text, label)
	sb.API("POST", "/api/v1/tasks/"+q.ID+"/cancel", nil, nil)

	// 3. Headless run: completes on its own and reports usage with cost.
	h, err := sb.CreateTaskFor("claude", "Usage check", "Reply with exactly the word OK and nothing else. Do not use any tools.", "research", "headless")
	if err != nil {
		t.Fatal(err)
	}
	h, err = sb.WaitStatus(h.ID, 120*time.Second, domain.StatusCompleted, domain.StatusFailed)
	if err != nil || h.Status != domain.StatusCompleted {
		t.Fatalf("headless task: %v %s", err, h.StatusReason)
	}
	var d struct {
		Usage []api.AgentUsageDTO `json:"usage"`
	}
	sb.API("GET", "/api/v1/tasks/"+h.ID, nil, &d)
	if len(d.Usage) == 0 || d.Usage[0].OutputTokens == 0 || d.Usage[0].CostUSD == nil {
		t.Fatalf("no provider-reported usage recorded: %+v", d.Usage)
	}
	t.Logf("headless usage: %d in / %d out tokens, $%.5f (%s)", d.Usage[0].InputTokens, d.Usage[0].OutputTokens, *d.Usage[0].CostUSD, d.Usage[0].Source)
}

// waitForApproval returns the task's first pending approval request. Claude's workspace-trust
// prompt is answered once on the way, through the terminal API as a user would on the
// Terminal tab (Down, Enter): the output includes scrollback, and pressing Down, Enter again
// could land on Claude's own permission dialog ("don't ask again").
func waitForApproval(t *testing.T, sb *selftest.Sandbox, task api.TaskDTO, timeout time.Duration) api.ApprovalDTO {
	t.Helper()
	trusted := false
	for deadline := time.Now().Add(timeout); time.Now().Before(deadline); time.Sleep(time.Second) {
		var out struct {
			Output string `json:"output"`
		}
		sb.API("GET", "/api/v1/sessions/"+task.SessionID+"/output?lines=80", nil, &out)
		if !trusted && strings.Contains(strings.ToLower(out.Output), "yes, i trust this folder") {
			trusted = true
			sb.API("POST", "/api/v1/sessions/"+task.SessionID+"/input", map[string]any{"keys": []string{"Down", "Enter"}}, nil)
			time.Sleep(2 * time.Second)
		}
		var list struct {
			Approvals []api.ApprovalDTO `json:"approvals"`
		}
		sb.API("GET", "/api/v1/approvals?status=pending&task_id="+task.ID, nil, &list)
		if len(list.Approvals) > 0 {
			return list.Approvals[0]
		}
	}
	var out struct {
		Output string `json:"output"`
	}
	sb.API("GET", "/api/v1/sessions/"+task.SessionID+"/output?lines=60", nil, &out)
	t.Fatalf("no structured approval request arrived; terminal shows:\n%s", out.Output)
	return api.ApprovalDTO{}
}

// pickOption reads the single question Claude sent and returns its text and the label of the
// option matching want (case-insensitive), as the phone's question card would send them.
func pickOption(t *testing.T, toolInput, want string) (question, label string) {
	t.Helper()
	var in struct {
		Questions []struct {
			Question string `json:"question"`
			Options  []struct {
				Label string `json:"label"`
			} `json:"options"`
		} `json:"questions"`
	}
	if err := json.Unmarshal([]byte(toolInput), &in); err != nil || len(in.Questions) != 1 {
		t.Fatalf("want one question in the tool input (%v): %s", err, toolInput)
	}
	for _, o := range in.Questions[0].Options {
		if strings.EqualFold(strings.TrimSpace(o.Label), want) {
			return in.Questions[0].Question, o.Label
		}
	}
	t.Fatalf("no option %q in the question: %s", want, toolInput)
	return "", ""
}

// lastReply is the agent's last message, as the task's newest waiting-for-input Inbox item shows it.
func lastReply(t *testing.T, sb *selftest.Sandbox, taskID string) string {
	t.Helper()
	var inbox struct {
		Notifications []api.NotificationDTO `json:"notifications"`
	}
	sb.API("GET", "/api/v1/notifications?type=agent.waiting_for_input&task_id="+taskID, nil, &inbox)
	if len(inbox.Notifications) == 0 {
		t.Fatal("no waiting-for-input Inbox item")
	}
	return inbox.Notifications[0].Detail
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }
