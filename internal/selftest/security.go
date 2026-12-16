package selftest

import (
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent/mock"
	"github.com/vietnguyen87/v-agents/internal/api"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

// nextPending waits for the next pending approval of a task.
func (s *Sandbox) nextPending(taskID string, timeout time.Duration) (api.ApprovalDTO, error) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var list struct {
			Approvals []api.ApprovalDTO `json:"approvals"`
		}
		if _, err := s.API("GET", "/api/v1/approvals?status=pending&task_id="+taskID, nil, &list); err != nil {
			return api.ApprovalDTO{}, err
		}
		if len(list.Approvals) == 1 {
			return list.Approvals[0], nil
		}
		time.Sleep(200 * time.Millisecond)
	}
	return api.ApprovalDTO{}, errors.New("no pending approval in time")
}

// stepApprovalReview: a command whose tail is pushed out of view is stored and shown whole,
// is high risk and gets no Inbox quick approve; a request too long to store whole is
// refused for approval (409) and can only be rejected.
func stepApprovalReview(sb *Sandbox) (string, error) {
	t, err := sb.CreateTask("Long approval", "operations", "headless", "approve_long")
	if err != nil {
		return "", err
	}
	a, err := sb.nextPending(t.ID, 15*time.Second)
	if err != nil {
		return "", err
	}
	if a.Target != mock.LongCommand || a.InputCut || a.InboxFit || a.RiskLevel != "high" {
		return "", fmt.Errorf("long command: whole=%v cut=%v inbox_fit=%v risk=%s", a.Target == mock.LongCommand, a.InputCut, a.InboxFit, a.RiskLevel)
	}
	if _, err := sb.API("POST", "/api/v1/approvals/"+a.ID+"/reject", map[string]string{"task_id": t.ID}, nil); err != nil {
		return "", err
	}
	cut, err := sb.nextPending(t.ID, 15*time.Second)
	if err != nil {
		return "", err
	}
	if !cut.InputCut || cut.InboxFit {
		return "", fmt.Errorf("cut command: cut=%v inbox_fit=%v", cut.InputCut, cut.InboxFit)
	}
	if code, _ := sb.API("POST", "/api/v1/approvals/"+cut.ID+"/approve", map[string]string{"task_id": t.ID}, nil); code != http.StatusConflict {
		return "", fmt.Errorf("approving a cut request returned %d, want 409", code)
	}
	if _, err := sb.API("POST", "/api/v1/approvals/"+cut.ID+"/reject", map[string]string{"task_id": t.ID}, nil); err != nil {
		return "", err
	}
	if _, err := sb.WaitStatus(t.ID, 15*time.Second, domain.StatusCompleted); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d-byte command with a hidden tail stored whole, risk high, no Inbox quick approve; %d-byte request marked cut, approve → 409, reject delivered",
		len(a.Target), len(mock.CutCommand)), nil
}

// stepHostCheck: a Host header naming another site (DNS rebinding) gets 421; loopback works.
func stepHostCheck(sb *Sandbox) (string, error) {
	status := func(host string) (int, error) {
		req, err := http.NewRequest("GET", sb.Base+"/health", nil)
		if err != nil {
			return 0, err
		}
		if host != "" {
			req.Host = host
		}
		resp, err := sb.http.Do(req)
		if err != nil {
			return 0, err
		}
		resp.Body.Close()
		return resp.StatusCode, nil
	}
	if code, err := status("rebind.evil.example"); err != nil || code != http.StatusMisdirectedRequest {
		return "", fmt.Errorf("Host rebind.evil.example: %d %v, want 421", code, err)
	}
	if code, err := status("localhost:1"); err != nil || code != http.StatusOK {
		return "", fmt.Errorf("Host localhost: %d %v, want 200", code, err)
	}
	if code, err := status(""); err != nil || code != http.StatusOK {
		return "", fmt.Errorf("Host 127.0.0.1: %d %v, want 200", code, err)
	}
	return "Host rebind.evil.example → 421; localhost and 127.0.0.1 → 200", nil
}

// stepLockout: bad tokens from this address lock out further bad tokens (429), never the
// valid one.
func stepLockout(sb *Sandbox) (string, error) {
	for i := 0; i < 12; i++ {
		sb.Do("GET", "/api/v1/auth/check", "pat_wrongwrongwrongwrongwrongwrong", nil, nil)
	}
	if code, _ := sb.Do("GET", "/api/v1/auth/check", "pat_wrongwrongwrongwrongwrongwrong", nil, nil); code != http.StatusTooManyRequests {
		return "", fmt.Errorf("bad token after 12 failures returned %d, want 429", code)
	}
	if code, err := sb.API("GET", "/api/v1/auth/check", nil, nil); err != nil {
		return "", fmt.Errorf("valid token after 13 failures returned %d: %w", code, err)
	}
	return "13 bad tokens → 429 for bad tokens; the valid token still → 200", nil
}
