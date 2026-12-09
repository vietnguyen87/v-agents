package workspace

import (
	"context"
	"errors"
	"time"

	"personal-ai-workspace/internal/domain"
)

// ErrRepositoryExists refuses a repository whose name or path is already registered.
var ErrRepositoryExists = errors.New("a repository with this name or path is already registered")

// RepositoryStore keeps registered repositories. It joins the transaction carried in ctx.
type RepositoryStore interface {
	// Insert stores r, or returns ErrRepositoryExists when its name or path is taken.
	Insert(ctx context.Context, r domain.Repository) error
	// List returns every repository sorted by name.
	List(ctx context.Context) ([]domain.Repository, error)
	// Find returns the repository whose ID or name is idOrName; ok is false when none is.
	Find(ctx context.Context, idOrName string) (r domain.Repository, ok bool, err error)
}

// GitRunner starts git processes. The adapter (internal/gitexec) hardens every call so
// that nothing the repository configures runs as hostd, and bounds its time and output.
type GitRunner interface {
	// Reader returns a runner for read-only commands in the work tree dir.
	Reader(dir string) Git
	// Mutator returns a runner for commands that change worktrees or refs: repository
	// hooks are switched off and a call may take longer than a read.
	Mutator(dir string) Git
	// Plain runs git in dir without the hardening.
	Plain(dir string, args ...string) (string, error)
}

// Git runs git commands in one work tree.
type Git interface {
	// Run executes git and returns at most limit bytes of its output (0: the adapter's
	// cap, and more is an error); over reports that output was dropped. When git ran and
	// failed, the error has an ExitCode() int method returning its exit status.
	Run(limit int, args ...string) (out string, over bool, err error)
	// Patterned returns a runner that reads pathspecs as patterns (check-ignore refuses
	// literal ones).
	Patterned() Git
	// WithEnv returns a runner that adds env to each command's environment.
	WithEnv(env ...string) Git
	// WithConfig returns a runner that passes each "key=value" setting as `-c` to git.
	WithConfig(settings ...string) Git
	// WithTimeout returns a runner whose calls each run for at most d.
	WithTimeout(d time.Duration) Git
}
