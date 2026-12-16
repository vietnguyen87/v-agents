// Package hookclient forwards provider hook events from an agent process to the
// daemon. It runs inside `hostd hook` (called by Claude Code or Codex) and the mock agent.
// Connection details come from the environment the launcher sets for the agent.
package hookclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
)

// Environment variables set by `hostd run-agent` for every managed agent process.
const (
	EnvURL    = agent.EnvHookURL
	EnvToken  = agent.EnvHookToken
	EnvTaskID = agent.EnvTaskID
)

// Decision is the daemon's answer to a permission request (agent.HookDecision) on the wire.
type Decision struct {
	Decision   string `json:"decision"` // "allow", "deny", or "" (no answer: fall back to the terminal prompt)
	Message    string `json:"message"`
	ApprovalID string `json:"approval_id"`
	// UpdatedInput replaces the tool's input on "allow". Claude's AskUserQuestion needs it:
	// the original questions plus the chosen answers. Never set for other tools.
	UpdatedInput map[string]any `json:"updated_input,omitempty"`
}

// Client posts hook payloads to the daemon.
type Client struct {
	URL    string
	Token  string
	TaskID string
	HTTP   *http.Client
}

// FromEnv builds a client from the launcher environment.
func FromEnv() (*Client, error) {
	c := &Client{URL: os.Getenv(EnvURL), Token: os.Getenv(EnvToken), TaskID: os.Getenv(EnvTaskID)}
	if c.URL == "" || c.Token == "" || c.TaskID == "" {
		return nil, errors.New("not running under the agent launcher (PA_HOOK_* not set)")
	}
	return c, nil
}

// Send posts one event. wait is the longest time to wait for the daemon's reply.
func (c *Client) Send(provider, event string, payload []byte, wait time.Duration) (Decision, error) {
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	url := fmt.Sprintf("%s/api/v1/hooks/%s/%s?task_id=%s", c.URL, provider, event, c.TaskID)
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return Decision{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Hook-Token", c.Token)
	hc := c.HTTP
	if hc == nil {
		hc = &http.Client{Timeout: wait}
	}
	resp, err := hc.Do(req)
	if err != nil {
		return Decision{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return Decision{}, fmt.Errorf("daemon returned %d: %s", resp.StatusCode, bytes.TrimSpace(body))
	}
	var d Decision
	_ = json.Unmarshal(body, &d)
	return d, nil
}

// PermissionOutput renders a decision in the PermissionRequest hook output format
// shared by Claude Code and Codex. It returns nil when there is no decision, so the
// provider shows its own prompt instead.
func PermissionOutput(d Decision) []byte {
	var decision map[string]any
	switch d.Decision {
	case "allow":
		decision = map[string]any{"behavior": "allow"}
		if d.UpdatedInput != nil {
			decision["updatedInput"] = d.UpdatedInput
		}
	case "deny":
		msg := d.Message
		if msg == "" {
			msg = "Rejected by the user from the control center."
		}
		decision = map[string]any{"behavior": "deny", "message": msg}
	default:
		return nil
	}
	out, _ := json.Marshal(map[string]any{
		"hookSpecificOutput": map[string]any{"hookEventName": "PermissionRequest", "decision": decision},
	})
	return out
}
