// Package workspace owns registered repositories, git worktree isolation and the
// task context handed to agents. Every path goes through the security PathGuard.
package workspace

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/storage"
)

type Manager struct {
	db           *gorm.DB
	guard        *security.PathGuard
	worktreeRoot string
}

func NewManager(db *gorm.DB, guard *security.PathGuard, worktreeRoot string) *Manager {
	return &Manager{db: db, guard: guard, worktreeRoot: worktreeRoot}
}

// Guard exposes the filesystem boundary.
func (m *Manager) Guard() *security.PathGuard { return m.guard }

var repoName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// AddRepository registers a git repository inside an allowed root.
func (m *Manager) AddRepository(name, path string) (storage.Repository, error) {
	real, err := m.guard.Check(path)
	if err != nil {
		return storage.Repository{}, err
	}
	if name == "" {
		name = filepath.Base(real)
	}
	if !repoName.MatchString(name) {
		return storage.Repository{}, errors.New("repository name may only contain letters, digits, '.', '_' and '-' (max 64)")
	}
	if !IsGitRepo(real) {
		return storage.Repository{}, fmt.Errorf("%s is not a git repository", real)
	}
	branch, _ := git(real, "rev-parse", "--abbrev-ref", "HEAD")
	rec := storage.Repository{ID: uuid.NewString(), Name: name, Path: real, DefaultBranch: strings.TrimSpace(branch), CreatedAt: time.Now().UTC()}
	if err := m.db.Create(&rec).Error; err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return rec, errors.New("a repository with this name or path is already registered")
		}
		return rec, err
	}
	return rec, nil
}

func (m *Manager) ListRepositories() ([]storage.Repository, error) {
	var out []storage.Repository
	return out, m.db.Order("name").Find(&out).Error
}

// FindRepository looks a repository up by ID or name.
func (m *Manager) FindRepository(idOrName string) (storage.Repository, error) {
	var rec storage.Repository
	err := m.db.Where("id = ? OR name = ?", idOrName, idOrName).First(&rec).Error
	if err != nil {
		return rec, fmt.Errorf("repository %q is not registered", idOrName)
	}
	return rec, nil
}

// IsGitRepo reports whether dir is inside a git work tree.
func IsGitRepo(dir string) bool {
	out, err := git(dir, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(out) == "true"
}

// CreateWorktree adds an isolated worktree on a new branch for a task.
func (m *Manager) CreateWorktree(repoPath, taskID string) (path, branch string, err error) {
	if _, err := m.guard.Check(repoPath); err != nil {
		return "", "", err
	}
	short := taskID
	if len(short) > 8 {
		short = short[:8]
	}
	branch = "agent/" + short
	path = filepath.Join(m.worktreeRoot, filepath.Base(repoPath)+"-"+short)
	if err := os.MkdirAll(m.worktreeRoot, 0o700); err != nil {
		return "", "", err
	}
	if _, err := newMutator(repoPath).git("worktree", "add", "-b", branch, path, "HEAD"); err != nil {
		return "", "", fmt.Errorf("git worktree add: %w", err)
	}
	return path, branch, nil
}

// CurrentBranch returns the checked-out branch of dir, or "".
func CurrentBranch(dir string) string {
	out, err := git(dir, "rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// git runs git with fixed arguments (never through a shell).
func git(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return out.String(), errors.New(strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// Git is exported for read-only health checks.
func Git(dir string, args ...string) (string, error) { return git(dir, args...) }

// categoryGuidance gives the agent a one-line framing per task category. Project
// instructions (CLAUDE.md, AGENTS.md) stay with the provider's native context.
var categoryGuidance = map[string]string{
	"coding":        "Implement the change described below.",
	"code_review":   "Review the code described below. Report findings; do not modify files unless asked.",
	"testing":       "Write or run tests for the work described below and report results.",
	"debugging":     "Find the root cause of the problem below before changing code.",
	"research":      "Research the question below and summarise findings. Do not modify files.",
	"design":        "Propose a design for the work below before implementing anything.",
	"documentation": "Write or update documentation for the topic below.",
	"operations":    "Carry out the operational task below. Ask before any destructive or production action.",
}

// Categories lists supported task categories.
var Categories = []string{"coding", "code_review", "testing", "debugging", "research", "design", "documentation", "operations"}

// ValidCategory reports whether c is supported.
func ValidCategory(c string) bool { _, ok := categoryGuidance[c]; return ok }

// BuildPrompt assembles the task context sent to the agent.
func BuildPrompt(t storage.Task) string {
	var b strings.Builder
	if g := categoryGuidance[t.Category]; g != "" {
		b.WriteString(g)
		b.WriteString("\n\n")
	}
	b.WriteString("Task: ")
	b.WriteString(t.Title)
	if d := strings.TrimSpace(t.Description); d != "" {
		b.WriteString("\n\n")
		b.WriteString(d)
	}
	if t.WorktreePath != "" {
		b.WriteString("\n\nYou are working in an isolated git worktree on branch " + t.Branch + ".")
	}
	return b.String()
}
