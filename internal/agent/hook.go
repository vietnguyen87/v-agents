package agent

// Environment variables `hostd run-agent` sets for every managed agent process; the hook
// client reads them to reach the daemon.
const (
	EnvHookURL   = "PA_HOOK_URL"
	EnvHookToken = "PA_HOOK_TOKEN"
	EnvTaskID    = "PA_TASK_ID"
)

// HookDecision is the daemon's answer to a permission hook. The hook client sends it to
// the agent process in its own wire format.
type HookDecision struct {
	Decision   string // "allow", "deny", or "" (no answer: fall back to the terminal prompt)
	Message    string
	ApprovalID string
	// UpdatedInput replaces the tool's input on "allow". Claude's AskUserQuestion needs it:
	// the original questions plus the chosen answers. Never set for other tools.
	UpdatedInput map[string]any
}
