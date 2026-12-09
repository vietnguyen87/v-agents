package workspace_test

import (
	"personal-ai-workspace/internal/gitexec"
	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/workspace"
)

// wsGit runs the workspace's git operations through the real git adapter; they need no
// repository store and check no path.
var wsGit = workspace.NewManager(nil, security.NewPathGuard(nil), gitexec.New(), "")
