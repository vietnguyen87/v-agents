package workspace

// Methods that expose this package's git functions on the Manager, so the task use cases
// reach them through one port (task.Worktrees) and tests can replace them.

// CheckPath resolves p and refuses it outside the allowed folders.
func (m *Manager) CheckPath(p string) (string, error) { return m.guard.Check(p) }

func (m *Manager) IsGitRepo(dir string) bool                  { return IsGitRepo(dir) }
func (m *Manager) Toplevel(dir string) (string, error)        { return Toplevel(dir) }
func (m *Manager) CurrentBranch(dir string) string            { return CurrentBranch(dir) }
func (m *Manager) HeadCommit(dir string) (string, error)      { return HeadCommit(dir) }
func (m *Manager) EmptyTree(dir string) string                { return EmptyTree(dir) }
func (m *Manager) RefUpdated(repo, ref string) string         { return RefUpdated(repo, ref) }
func (m *Manager) FetchRef(repo, remote, branch string) error { return FetchRef(repo, remote, branch) }

func (m *Manager) StartRef(repo, ref string) (resolve, remote, branch string, err error) {
	return StartRef(repo, ref)
}

func (m *Manager) ResolveStart(repo, ref string) (string, error) { return ResolveStart(repo, ref) }

func (m *Manager) CopyIncluded(repoPath, worktreePath string) (IncludeResult, error) {
	return CopyIncluded(repoPath, worktreePath)
}
