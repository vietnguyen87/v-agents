package selftest

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/vietnguyen87/v-agents/internal/api"
	"github.com/vietnguyen87/v-agents/internal/approval"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

// stepQuestion: an agent question (Claude's AskUserQuestion) is answered from the API, not
// approved. A plain approve and an incomplete answer are refused; a full answer reaches the
// agent as its updated input, and the request ends "answered".
func stepQuestion(sb *Sandbox) (string, error) {
	t, err := sb.CreateTask("Answer a question", "coding", "headless", "question")
	if err != nil {
		return "", err
	}
	a, err := sb.nextPending(t.ID, 15*time.Second)
	if err != nil {
		return "", err
	}
	if a.Action != approval.AskUserQuestion || a.RiskLevel != "low" {
		return "", fmt.Errorf("question request: action=%s risk=%s", a.Action, a.RiskLevel)
	}
	if code, _ := sb.API("POST", "/api/v1/approvals/"+a.ID+"/approve", map[string]string{"task_id": t.ID}, nil); code != http.StatusConflict {
		return "", fmt.Errorf("plain approve of a question returned %d, want 409", code)
	}
	db, checks := "Which database should the task use?", "Which checks should run?"
	partial := map[string]any{"task_id": t.ID, "answers": map[string]string{db: "Postgres"}}
	if code, _ := sb.API("POST", "/api/v1/approvals/"+a.ID+"/answer", partial, nil); code != http.StatusBadRequest {
		return "", fmt.Errorf("an answer missing a question returned %d, want 400", code)
	}
	full := map[string]any{"task_id": t.ID, "answers": map[string]string{db: "Postgres", checks: "Unit, Lint"}}
	if _, err := sb.API("POST", "/api/v1/approvals/"+a.ID+"/answer", full, nil); err != nil {
		return "", err
	}
	done, err := sb.WaitStatus(t.ID, 15*time.Second, domain.StatusCompleted)
	if err != nil {
		return "", err
	}
	var out struct {
		Output string `json:"output"`
	}
	sb.API("GET", "/api/v1/sessions/"+done.SessionID+"/output?lines=200", nil, &out)
	want := `answers received: {"Which checks should run?":"Unit, Lint","Which database should the task use?":"Postgres"}`
	if !strings.Contains(out.Output, want) {
		return "", errors.New("agent output does not show the answers it received")
	}
	var list struct {
		Approvals []api.ApprovalDTO `json:"approvals"`
	}
	sb.API("GET", "/api/v1/approvals?task_id="+t.ID, nil, &list)
	if len(list.Approvals) != 1 || list.Approvals[0].Status != domain.ApprovalAnswered {
		return "", fmt.Errorf("question request not recorded as answered: %+v", list.Approvals)
	}
	return "question answered over the API → agent printed both answers (multi-select joined) → COMPLETED, request answered; plain approve 409, incomplete answer 400", nil
}
