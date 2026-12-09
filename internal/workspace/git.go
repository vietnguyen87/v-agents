package workspace

import (
	"errors"
	"fmt"
	"time"
)

// reader wraps a Git runner with the helpers the policy code uses.
type reader struct{ g Git }

func (m *Manager) reader(dir string) reader  { return reader{m.git.Reader(dir)} }
func (m *Manager) mutator(dir string) reader { return reader{m.git.Mutator(dir)} }

func (r reader) run(limit int, args ...string) (string, bool, error) { return r.g.Run(limit, args...) }

func (r reader) git(args ...string) (string, error) {
	out, _, err := r.g.Run(0, args...)
	return out, err
}

func (r reader) patterned() reader                  { return reader{r.g.Patterned()} }
func (r reader) withEnv(env ...string) reader       { return reader{r.g.WithEnv(env...)} }
func (r reader) withConfig(kv ...string) reader     { return reader{r.g.WithConfig(kv...)} }
func (r reader) withTimeout(d time.Duration) reader { return reader{r.g.WithTimeout(d)} }

// exitCode returns the exit status of a failed git call, or -1 when git did not run to
// completion (timeout, output cap, not started).
func exitCode(err error) int {
	var ec interface{ ExitCode() int }
	if errors.As(err, &ec) {
		return ec.ExitCode()
	}
	return -1
}

// addWorktree runs `git worktree add --no-checkout <args>` from repo, then checks the files
// out from inside the new worktree at path. Config can depend on where it is read
// (includeIf onbranch:agent/** or gitdir:**/worktrees/**), so filter drivers are listed and
// blanked where the checkout happens; listing them from repo would miss those.
func (m *Manager) addWorktree(repo, path string, args ...string) error {
	if _, err := m.mutator(repo).git(append([]string{"worktree", "add", "--no-checkout"}, args...)...); err != nil {
		return fmt.Errorf("git worktree add: %w", err)
	}
	// Like the checkout worktree add does itself: no submodules, whatever submodule.recurse says.
	if _, err := m.mutator(path).git("reset", "--hard", "-q", "--no-recurse-submodules", "HEAD"); err != nil {
		return fmt.Errorf("git checkout in the new worktree: %w", err)
	}
	return nil
}
