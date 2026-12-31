// Package workspace owns registered repositories, git worktree isolation and the
// task context handed to agents. Every path goes through the security PathGuard.
package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/security"
)

type Manager struct {
	repos        RepositoryStore
	guard        *security.PathGuard
	git          GitRunner
	worktreeRoot string
}

func NewManager(repos RepositoryStore, guard *security.PathGuard, git GitRunner, worktreeRoot string) *Manager {
	return &Manager{repos: repos, guard: guard, git: git, worktreeRoot: worktreeRoot}
}

// Guard exposes the filesystem boundary.
func (m *Manager) Guard() *security.PathGuard { return m.guard }

var repoName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

// AddRepository registers a git repository inside an allowed root.
func (m *Manager) AddRepository(ctx context.Context, name, path string) (domain.Repository, error) {
	real, err := m.guard.Check(path)
	if err != nil {
		return domain.Repository{}, err
	}
	if name == "" {
		name = filepath.Base(real)
	}
	if !repoName.MatchString(name) {
		return domain.Repository{}, errors.New("repository name may only contain letters, digits, '.', '_' and '-' (max 64)")
	}
	if !m.IsGitRepo(real) {
		return domain.Repository{}, fmt.Errorf("%s is not a git repository", real)
	}
	branch, _ := m.reader(real).git("rev-parse", "--abbrev-ref", "HEAD")
	rec := domain.Repository{ID: uuid.NewString(), Name: name, Path: real, DefaultBranch: strings.TrimSpace(branch), CreatedAt: time.Now().UTC()}
	if err := m.repos.Insert(ctx, rec); err != nil {
		return rec, err
	}
	return rec, nil
}

func (m *Manager) ListRepositories(ctx context.Context) ([]domain.Repository, error) {
	return m.repos.List(ctx)
}

// FindRepository looks a repository up by ID or name.
func (m *Manager) FindRepository(ctx context.Context, idOrName string) (domain.Repository, error) {
	rec, ok, err := m.repos.Find(ctx, idOrName)
	if err != nil || !ok {
		return domain.Repository{}, fmt.Errorf("repository %q is not registered", idOrName)
	}
	return rec, nil
}

// IsGitRepo reports whether dir is inside a git work tree.
func (m *Manager) IsGitRepo(dir string) bool {
	out, err := m.reader(dir).git("rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(out) == "true"
}

// CreateWorktree adds an isolated worktree on a new branch for a task, starting at the
// commit start (ResolveStart's result); "" starts at the main checkout's HEAD.
func (m *Manager) CreateWorktree(repoPath, taskID, start string) (path, branch string, err error) {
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
	if start == "" {
		start = "HEAD"
	}
	if err := m.addWorktree(repoPath, path, "-b", branch, "--end-of-options", path, start); err != nil {
		return "", "", err
	}
	return path, branch, nil
}

// CurrentBranch returns the checked-out branch of dir, or "".
func (m *Manager) CurrentBranch(dir string) string {
	out, err := m.reader(dir).git("rev-parse", "--abbrev-ref", "HEAD")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// Git runs a read-only git command in dir (repository health checks).
func (m *Manager) Git(dir string, args ...string) (string, error) { return m.reader(dir).git(args...) }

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

// handoffInstruction asks the agent to end a stopping turn with a hand-off the user can
// act on from the phone Inbox. The text is for the agent only: the app never parses the
// reply, and agents that ignore it break nothing.
const handoffInstruction = `When you stop (the task is done, you are blocked, or you need a decision from me),
start your final reply with a hand-off I can act on from my phone, in the language this
task was written in; anything else goes after it. Plain text, at most about 15 lines.
Leave out any part with nothing to say, except Checks. After a short follow-up turn that
changed nothing, one or two lines are enough.

State: done | partial | not done | blocked | need decision. Confidence: HIGH | MED | LOW.
  Then the one thing you need from me, if anything.
Changed: what the system does now that it did not before, as behaviour, not a file list.
Checks: each check you ran, with its command and result: passed, failed, skipped
  (you chose not to run it, say why) or blocked (it could not run, say what is missing).
  If you ran nothing, write "Checks: none run".
Unclear: what you could not verify or are unsure of.
Decisions: choices I might disagree with, assumptions, anything done differently from
  what I asked.
Risk: what could break, and the one or two places in the diff to read first.
Next: the next action and its owner (me, you, or someone named).

Put long material (diagrams, full analyses, long tables) in a file in the working
directory, in an existing reports or docs folder if there is one, and name the file in
the hand-off. If this task says not to modify files, do not paste the long material into
the reply either: offer to write it to a file.

Run each check you report as a command of its own: not piped into tail, head or grep, and
not chained with other commands, so its exit status is the check's result. If the output is
long, send it to a temporary file outside the repository and read that file.

Keep what you observed separate from what you recommend. Confidence follows the evidence,
not your feeling: HIGH only when the checks that prove the main behaviour passed in this
session and nothing important is under Unclear; MED when checks are partial or rest on
assumptions; LOW when key checks were skipped or blocked, or the root cause is not proven.
Never say a check passed unless you ran it in this session.`

// criteriaHandoff is the hand-off instruction's extra line for a task with acceptance
// criteria. Like the rest of the hand-off, the app does not parse the answer.
const criteriaHandoff = `Acceptance criteria: answer each number above: met, not met or not checked, with the check that shows it.`

// handoffFocus adds one category-specific line after the hand-off instruction.
// Categories without an entry get no extra line.
var handoffFocus = map[string]string{
	"code_review": "List findings by severity, each with file:line and why it matters; Changed is usually empty.",
	"debugging":   "State the root cause and the evidence that proves it, separately from any fix.",
	"research":    "Start with the answer and name your sources.",
	"operations":  "Say exactly what ran, on which environment, and how to roll it back.",
}

// Categories lists supported task categories.
var Categories = []string{"coding", "code_review", "testing", "debugging", "research", "design", "documentation", "operations"}

// ValidCategory reports whether c is supported.
func ValidCategory(c string) bool { _, ok := categoryGuidance[c]; return ok }

// BuildPrompt assembles the task context sent to the agent.
func BuildPrompt(t domain.Task) string {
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
	if len(t.AcceptanceCriteria) > 0 {
		b.WriteString("\n\nAcceptance criteria:")
		for i, c := range t.AcceptanceCriteria {
			fmt.Fprintf(&b, "\n%d. %s", i+1, c)
		}
	}
	if t.WorktreePath != "" {
		b.WriteString("\n\nYou are working in an isolated git worktree on branch " + t.Branch + ".")
	}
	b.WriteString("\n\n")
	b.WriteString(handoffInstruction)
	if len(t.AcceptanceCriteria) > 0 {
		b.WriteString("\n\n")
		b.WriteString(criteriaHandoff)
	}
	if f := handoffFocus[t.Category]; f != "" {
		b.WriteString("\n\nFor this task: ")
		b.WriteString(f)
	}
	return b.String()
}
