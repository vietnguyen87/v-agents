package workspace_test

import (
	"github.com/vietnguyen87/v-agents/internal/gitexec"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

// wsGit runs the workspace's git operations through the real git adapter; they need no
// repository store and check no path.
var wsGit = workspace.NewManager(nil, security.NewPathGuard(nil), gitexec.New(), "")
