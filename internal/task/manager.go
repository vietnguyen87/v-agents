// Package task is the Task Manager: it owns task creation, the lifecycle state
// machine, execution in persistent terminal sessions, cancellation, resume and
// recovery after a daemon restart. Terminal client connections never change task
// state; only agent process facts and provider hook events do.
//
// It reaches storage, terminals, git and the other modules only through the ports in
// ports.go; internal/app wires the concrete adapters.
package task

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"personal-ai-workspace/internal/agent"
	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/terminal"
	"personal-ai-workspace/internal/workspace"
)

var (
	ErrNotFound         = errors.New("task not found")
	ErrInvalidState     = domain.ErrInvalidState
	ErrHookUnauthorized = errors.New("hook token does not match the task")
	// ErrNotWaiting means a reply arrived for a task that is no longer waiting for input.
	ErrNotWaiting = fmt.Errorf("%w: the task is no longer waiting for your input", ErrInvalidState)
)

// Options configures the manager.
type Options struct {
	MaxConcurrent   int
	TasksDir        string
	SessionPrefix   string
	HostdPath       string // executable used as the in-pane launcher and hook forwarder
	HookURL         string // loopback base URL hooks post to
	DefaultProvider string
	PollInterval    time.Duration
	// DefaultBaseRef is where a new worktree starts when the task names none ("": HEAD).
	DefaultBaseRef string
	// DefaultIsolation applies when a task does not choose ("": auto); RepoIsolation
	// overrides it per registered repository name.
	DefaultIsolation string
	RepoIsolation    map[string]string
}

// Deps are the manager's collaborators, all behind ports.
type Deps struct {
	Tasks     Repository
	Sessions  SessionStore
	Checks    CheckStore
	Tx        domain.TxRunner
	Now       domain.Clock
	Runner    SessionRunner
	Worktrees Worktrees
	Providers Providers
	Approvals Approvals
	Events    Events
	Audit     Auditor
	Usage     UsageRecorder
	Inbox     Inbox
	Log       *slog.Logger
}

// Manager implements the task lifecycle.
type Manager struct {
	d   Deps
	opt Options

	mu          sync.Mutex      // serialises state changes and scheduling; taken before any transaction
	wtBusy      map[string]bool // task ID -> its worktree is being inspected or removed (under mu)
	transcripts sync.Map        // task ID -> provider transcript path reported by hooks
	hooked      sync.Map        // session ID -> true once any hook arrived from that session
	prompts     sync.Map        // session ID -> kind of the startup prompt currently announced

	rolloutMu      sync.Mutex       // serialises transcript command reads
	rolloutOffsets map[string]int64 // "taskID|transcript path" -> offset read so far (under rolloutMu)
}

func NewManager(d Deps, opt Options) *Manager {
	if opt.PollInterval == 0 {
		opt.PollInterval = 2 * time.Second
	}
	if d.Now == nil {
		d.Now = domain.SystemClock
	}
	return &Manager{d: d, opt: opt}
}

// SetHookURL updates the loopback URL once the listener is known.
func (m *Manager) SetHookURL(u string) { m.opt.HookURL = u }

// CreateRequest is the input for a new task.
type CreateRequest struct {
	Title        string `json:"title"`
	Description  string `json:"description"`
	RepositoryID string `json:"repository_id"`
	WorkingDir   string `json:"working_dir"`
	Provider     string `json:"provider"`
	Category     string `json:"category"`
	Mode         string `json:"mode"`
	Isolation    string `json:"isolation"` // auto | worktree | none; "" = the repository's or the configured default
	// BranchFrom is where the task's worktree starts: a branch, remote-tracking ref or
	// commit ("" = workspace.default_base_ref). Needs worktree isolation.
	BranchFrom string `json:"branch_from"`
	Start      bool   `json:"start"`
}

// Create validates and stores a task in CREATED (and starts it when asked).
func (m *Manager) Create(ctx context.Context, req CreateRequest, actor string) (domain.Task, error) {
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || len(req.Title) > 200 {
		return domain.Task{}, errors.New("title must be 1-200 characters")
	}
	if len(req.Description) > 20000 {
		return domain.Task{}, errors.New("description is too long (max 20000 characters)")
	}
	if req.Category == "" {
		req.Category = "coding"
	}
	if !workspace.ValidCategory(req.Category) {
		return domain.Task{}, fmt.Errorf("unknown category %q (allowed: %s)", req.Category, strings.Join(workspace.Categories, ", "))
	}
	if req.Provider == "" {
		req.Provider = m.opt.DefaultProvider
	}
	prov, err := m.d.Providers.Get(req.Provider)
	if err != nil {
		return domain.Task{}, err
	}
	if req.Mode == "" {
		req.Mode = agent.ModeInteractive
	}
	if !agent.SupportsMode(prov, req.Mode) {
		return domain.Task{}, fmt.Errorf("provider %s does not support mode %q", req.Provider, req.Mode)
	}
	switch req.Isolation {
	case "", "auto", "worktree", "none":
	default:
		return domain.Task{}, errors.New("isolation must be auto, worktree or none")
	}
	req.BranchFrom = strings.TrimSpace(req.BranchFrom)

	ws := m.d.Worktrees
	var repoID, repoName, repoPath, dir string
	if req.RepositoryID != "" {
		repo, err := ws.FindRepository(ctx, req.RepositoryID)
		if err != nil {
			return domain.Task{}, err
		}
		repoID, repoName, repoPath, dir = repo.ID, repo.Name, repo.Path, repo.Path
		if req.WorkingDir != "" {
			sub := req.WorkingDir
			if !filepath.IsAbs(sub) {
				sub = filepath.Join(repo.Path, sub)
			}
			real, err := ws.CheckPath(sub)
			if err != nil {
				return domain.Task{}, err
			}
			if real != repo.Path && !strings.HasPrefix(real, repo.Path+string(filepath.Separator)) {
				return domain.Task{}, errors.New("working directory must be inside the repository")
			}
			dir = real
		}
	} else {
		if req.WorkingDir == "" {
			return domain.Task{}, errors.New("choose a repository or a working directory")
		}
		real, err := ws.CheckPath(req.WorkingDir)
		if err != nil {
			return domain.Task{}, err
		}
		dir = real
		if ws.IsGitRepo(real) {
			if top, err := ws.Toplevel(real); err == nil {
				repoPath = top
			}
		}
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return domain.Task{}, fmt.Errorf("working directory %s is not a directory", dir)
	}
	if req.Isolation == "" {
		// A default never refuses a task: outside a git repository a worktree default falls
		// back to auto, the value such tasks always had (nothing to isolate there).
		if req.Isolation = m.DefaultIsolation(repoName); req.Isolation == "worktree" && repoPath == "" {
			req.Isolation = "auto"
		}
	} else if req.Isolation == "worktree" && repoPath == "" {
		return domain.Task{}, errors.New("worktree isolation needs a git repository")
	}
	if req.BranchFrom != "" {
		// Only a new worktree can start elsewhere: "auto" may still run in the main checkout.
		if req.Isolation != "worktree" {
			return domain.Task{}, errors.New("branch from needs worktree isolation (the main checkout keeps what it has checked out)")
		}
		// A remote ref only has to exist locally now; launch fetches it first.
		resolve, _, _, err := ws.StartRef(repoPath, req.BranchFrom)
		if err == nil {
			_, err = ws.ResolveStart(repoPath, resolve)
		}
		if err != nil {
			return domain.Task{}, fmt.Errorf("branch from: %w", err)
		}
	}
	now := m.d.Now()
	t := domain.Task{
		ID: uuid.NewString(), Title: req.Title, Description: req.Description,
		RepositoryID: repoID, RepoPath: repoPath, WorkingDir: dir, Branch: ws.CurrentBranch(dir),
		Provider: req.Provider, Category: req.Category, Mode: req.Mode, Isolation: req.Isolation, BaseRef: req.BranchFrom,
		Status: domain.StatusCreated, CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	}
	if err := m.d.Tasks.Insert(ctx, t); err != nil {
		return t, err
	}
	m.d.Audit.Record(ctx, actor, "task.create", t.ID, fmt.Sprintf("provider=%s category=%s dir=%s isolation=%s base_ref=%s",
		t.Provider, t.Category, t.WorkingDir, t.Isolation, t.BaseRef))
	m.d.Events.Publish(ctx, event.Draft{Type: event.TaskCreated, Source: "task-manager", TaskID: t.ID,
		Message: "Task created: " + t.Title, Payload: map[string]any{"status": t.Status, "provider": t.Provider}})
	if req.Start {
		return m.Start(ctx, t.ID, actor)
	}
	return t, nil
}

// DefaultIsolation is the isolation a task in the named repository gets when it does not
// choose: the repository's configured override, else the configured default, else auto.
func (m *Manager) DefaultIsolation(repoName string) string {
	if v := m.opt.RepoIsolation[repoName]; v != "" {
		return v
	}
	if m.opt.DefaultIsolation != "" {
		return m.opt.DefaultIsolation
	}
	return "auto"
}

// DefaultBaseRef is where a new worktree starts when the task names no start point.
func (m *Manager) DefaultBaseRef() string { return m.opt.DefaultBaseRef }

// Get loads a task. Any failure to load it is ErrNotFound.
func (m *Manager) Get(ctx context.Context, id string) (domain.Task, error) {
	t, err := m.d.Tasks.Get(ctx, id)
	if err != nil {
		return t, ErrNotFound
	}
	return t, nil
}

// ByIDs returns the listed tasks, archived ones included, keyed by id. Unknown ids are absent.
func (m *Manager) ByIDs(ctx context.Context, ids []string) (map[string]domain.Task, error) {
	out := map[string]domain.Task{}
	if len(ids) == 0 {
		return out, nil
	}
	ts, err := m.d.Tasks.ByIDs(ctx, ids)
	if err != nil {
		return nil, err
	}
	for _, t := range ts {
		out[t.ID] = t
	}
	return out, nil
}

// ListFilter narrows List.
type ListFilter struct {
	Status          string
	IncludeArchived bool
	ActiveOnly      bool // queued or occupying a slot
	Limit           int
}

// List returns tasks, most recently active first.
func (m *Manager) List(ctx context.Context, f ListFilter) ([]domain.Task, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 200
	}
	return m.d.Tasks.List(ctx, f)
}

// Counts returns the number of tasks per status (non-archived); empty when unreadable.
func (m *Manager) Counts(ctx context.Context) map[domain.TaskStatus]int64 {
	out, err := m.d.Tasks.CountByStatus(ctx)
	if err != nil {
		m.d.Log.Warn("counting tasks failed", "err", err)
	}
	return out
}

// activeCount counts tasks occupying a slot; 0 when unreadable.
func (m *Manager) activeCount(ctx context.Context) int64 {
	n, err := m.d.Tasks.CountActive(ctx)
	if err != nil {
		m.d.Log.Warn("counting active tasks failed", "err", err)
	}
	return n
}

// transitionLocked moves a task to a new state. The stored change, its audit record, its
// event and the Inbox entry projected from that event commit in one transaction: when any
// of them fails nothing is stored, t is left as it was and the error is returned, so the
// phone is never left without the news of a state it cannot see. Callers hold m.mu (lock
// order: m.mu, then the transaction) and do no terminal or git work inside it.
func (m *Manager) transitionLocked(ctx context.Context, t *domain.Task, to domain.TaskStatus, reason string, f TransitionFacts) error {
	if t.Status == to && f == (TransitionFacts{}) {
		return nil
	}
	tr, err := t.TransitionTo(to, reason, m.d.Now())
	if err != nil {
		return err
	}
	var stored domain.Task
	err = m.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		var err error
		if stored, err = m.d.Tasks.ApplyTransition(ctx, t.ID, tr, f); err != nil || tr.From == to {
			return err
		}
		m.d.Audit.Record(ctx, "task-manager", "task.transition", t.ID, fmt.Sprintf("%s -> %s %s", tr.From, to, reason))
		_, err = m.d.Events.Publish(ctx, event.Draft{Type: event.TaskStatusChanged, Source: "task-manager", TaskID: t.ID,
			SessionID: stored.SessionID, Message: fmt.Sprintf("%s: %s → %s", stored.Title, tr.From, to),
			Payload: map[string]any{"from": tr.From, "to": to, "reason": reason}})
		return err
	})
	if err != nil {
		m.d.Log.Warn("task transition not stored", "task", t.ID, "from", tr.From, "to", to, "err", err)
		return err
	}
	if tr.Finished != nil {
		m.hooked.Delete(t.SessionID)
		m.prompts.Delete(t.SessionID)
	}
	*t = stored
	return nil
}

// Start launches a CREATED task, or queues it when all slots are busy.
func (m *Manager) Start(ctx context.Context, id, actor string) (domain.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.Get(ctx, id)
	if err != nil {
		return t, err
	}
	if t.Status != domain.StatusCreated {
		return t, fmt.Errorf("%w: only CREATED tasks can be started (task is %s); use resume for finished tasks", ErrInvalidState, t.Status)
	}
	if m.wtBusy[id] {
		return t, ErrWorktreeBusy
	}
	prov, err := m.d.Providers.Get(t.Provider)
	if err != nil {
		return t, err
	}
	if ok, why := m.d.Providers.Detect(prov); !ok {
		return t, fmt.Errorf("provider %s is not available: %s", t.Provider, why)
	}
	m.d.Audit.Record(ctx, actor, "task.start", t.ID, "")
	if m.activeCount(ctx) >= int64(m.opt.MaxConcurrent) {
		err := m.transitionLocked(ctx, &t, domain.StatusQueued, fmt.Sprintf("waiting for a free slot (max %d concurrent tasks)", m.opt.MaxConcurrent), TransitionFacts{})
		return t, err
	}
	return t, m.launchLocked(ctx, &t, "")
}

// launchLocked prepares isolation and context, starts the terminal session and marks
// the task RUNNING. On failure the task is marked FAILED. Callers hold m.mu.
func (m *Manager) launchLocked(ctx context.Context, t *domain.Task, resumeID string) error {
	fail := func(err error) error {
		m.transitionLocked(ctx, t, domain.StatusFailed, "launch failed: "+err.Error(), TransitionFacts{})
		m.d.Events.Publish(ctx, event.Draft{Type: event.AgentFailed, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID,
			Message: fmt.Sprintf("%s could not start: %s", t.Title, err)})
		return err
	}
	prov, err := m.d.Providers.Get(t.Provider)
	if err != nil {
		return fail(err)
	}
	taskDir := filepath.Join(m.opt.TasksDir, t.ID)
	if err := os.MkdirAll(taskDir, 0o700); err != nil {
		return fail(err)
	}
	if err := m.restoreWorktreeLocked(ctx, t); err != nil {
		return fail(err)
	}
	dir := t.WorkingDir
	ws := m.d.Worktrees
	if t.WorktreePath == "" && t.RepoPath != "" && m.needsWorktree(ctx, *t) {
		start, warning, err := m.startPoint(ctx, *t)
		if err != nil {
			return fail(err)
		}
		wt, branch, err := ws.CreateWorktree(t.RepoPath, t.ID, start)
		if err != nil {
			return fail(err)
		}
		rel, _ := filepath.Rel(t.RepoPath, t.WorkingDir)
		dir = filepath.Join(wt, rel)
		// Saved now, not with the RUNNING transition: a later launch failure must not lose
		// track of a worktree and branch that exist (a re-launch would then try to create
		// the branch again).
		if err := m.d.Tasks.SetWorktree(ctx, t.ID, wt, branch, dir); err != nil {
			return fail(err)
		}
		t.WorktreePath, t.Branch, t.WorkingDir = wt, branch, dir
		m.prepareWorktree(ctx, *t)
		if warning != nil {
			m.d.Events.Publish(ctx, *warning)
		}
	}
	facts := &LaunchFacts{}
	// The first launch records where the work tree started (the empty tree in a repository
	// without commits); resume and restart keep it, so the task's diff covers everything the
	// agent did across sessions. Tasks first launched before this was recorded keep an empty
	// base and fall back to their branch start at diff time.
	if t.StartedAt == nil && t.BaseCommit == "" && ws.IsGitRepo(dir) {
		base, err := ws.HeadCommit(dir)
		if err != nil {
			base = ws.EmptyTree(dir)
		}
		t.BaseCommit = base
		facts.BaseCommit = base
	}
	hookToken := security.NewSecret("hook_")
	launch, err := prov.Launch(agent.LaunchRequest{
		TaskID: t.ID, Prompt: m.promptFor(*t, resumeID), WorkingDir: dir, Mode: t.Mode, TaskDir: taskDir,
		ResumeSessionID: resumeID, ApprovalTimeout: m.d.Approvals.Timeout(),
		HookCommand: func(ev string) string {
			return terminal.ShellQuote(m.opt.HostdPath) + " hook --provider " + t.Provider + " --event " + ev
		},
	})
	if err != nil {
		return fail(err)
	}
	for name, body := range launch.Files {
		if err := os.WriteFile(filepath.Join(taskDir, name), body, 0o600); err != nil {
			return fail(err)
		}
	}
	now := m.d.Now()
	sess := domain.AgentSession{ID: uuid.NewString(), TaskID: t.ID, Provider: t.Provider, ProviderSessionID: launch.ProviderSessionID,
		WorkingDir: dir, State: domain.SessionActive, CreatedAt: now, UpdatedAt: now}
	sess.TmuxSession = m.opt.SessionPrefix + sess.ID[:8]
	sess.LogPath = filepath.Join(taskDir, sess.ID[:8]+".log")
	env := map[string]string{agent.EnvHookURL: m.opt.HookURL, agent.EnvHookToken: hookToken, agent.EnvTaskID: t.ID}
	for k, v := range launch.Env {
		env[k] = v
	}
	specPath := filepath.Join(taskDir, "launch-"+sess.ID[:8]+".json")
	spec := terminal.LaunchSpec{Argv: launch.Argv, Env: env, Dir: dir, Headless: launch.Headless}
	if launch.Headless {
		spec.LogPath = jsonLogPath(sess)
	}
	if err := terminal.WriteSpec(specPath, spec); err != nil {
		return fail(err)
	}
	if err := m.d.Sessions.Insert(ctx, sess); err != nil {
		return fail(err)
	}
	if err := m.d.Runner.Start(sess.TmuxSession, dir, []string{m.opt.HostdPath, "run-agent", "--spec", specPath}); err != nil {
		os.Remove(specPath)
		m.d.Sessions.SetState(ctx, sess.ID, domain.SessionEnded, m.d.Now())
		return fail(err)
	}
	if err := m.d.Runner.PipeTo(sess.TmuxSession, sess.LogPath); err != nil {
		m.d.Log.Warn("pipe-pane failed; output log unavailable", "session", sess.TmuxSession, "err", err)
	}
	facts.SessionID = sess.ID
	// Only a resumed id is known to exist. A new session's id is recorded when the agent
	// proves the conversation exists (its first hook, or the headless log at exit): an id
	// assigned at launch is not enough, because Claude can exit at its workspace-trust
	// screen before creating the conversation, and resuming that id then fails.
	facts.ProviderSessionID = resumeID
	facts.HookTokenHash = security.HashSecret(hookToken)
	if t.StartedAt == nil {
		started := m.d.Now()
		facts.StartedAt = &started
	}
	reason := "agent started"
	if resumeID != "" {
		reason = "agent resumed session " + resumeID
	} else if t.StartedAt != nil {
		reason = "agent restarted in a new session (no earlier conversation to resume)"
	}
	if err := m.transitionLocked(ctx, t, domain.StatusRunning, reason, TransitionFacts{Launch: facts}); err != nil {
		return err
	}
	m.d.Events.Publish(ctx, event.Draft{Type: event.AgentStarted, Source: t.Provider, TaskID: t.ID, SessionID: sess.ID,
		Message: fmt.Sprintf("%s started: %s", displayName(prov), t.Title),
		Payload: map[string]any{"tmux_session": sess.TmuxSession, "mode": t.Mode, "resumed": resumeID != ""}})
	return nil
}

func jsonLogPath(s domain.AgentSession) string {
	return strings.TrimSuffix(s.LogPath, ".log") + ".jsonl"
}

// screenPath is where the last rendered screen of a closed session is kept.
func screenPath(s domain.AgentSession) string {
	return strings.TrimSuffix(s.LogPath, ".log") + ".screen.txt"
}

// snapshotLines is how much scrollback is kept with the final screen; it matches
// the largest output request the API accepts.
const snapshotLines = 10000

// closeSession saves the session's final rendered screen (with scrollback and
// colours) and then kills it. The raw output log only holds the drawing commands of
// full-screen agents, so this snapshot is what Output shows once the session is gone.
func (m *Manager) closeSession(s domain.AgentSession) {
	if screen, err := m.d.Runner.Capture(s.TmuxSession, snapshotLines, true); err == nil && s.LogPath != "" {
		if err := os.WriteFile(screenPath(s), []byte(screen), 0o600); err != nil {
			m.d.Log.Warn("could not save final terminal screen", "session", s.TmuxSession, "err", err)
		}
	}
	_ = m.d.Runner.Kill(s.TmuxSession) // the raw output log stays on disk as a fallback
}

func displayName(p agent.Provider) string { return p.Capabilities().DisplayName }

func (m *Manager) promptFor(t domain.Task, resumeID string) string {
	if resumeID != "" {
		return "" // a resumed session continues its own context; the user types next steps
	}
	return workspace.BuildPrompt(t)
}

// needsWorktree decides isolation: always for "worktree", and for "auto" when
// another active task already works in the same repository's main checkout.
func (m *Manager) needsWorktree(ctx context.Context, t domain.Task) bool {
	switch t.Isolation {
	case "worktree":
		return true
	case "none":
		return false
	}
	n, err := m.d.Tasks.CountInMainCheckout(ctx, t.RepoPath, t.ID)
	if err != nil {
		m.d.Log.Warn("counting tasks in the main checkout failed", "task", t.ID, "err", err)
	}
	return n > 0
}

// Cancel stops a task. Active agents get Ctrl+C, then their session is closed.
func (m *Manager) Cancel(ctx context.Context, id, actor string) (domain.Task, error) {
	return m.end(ctx, id, actor, domain.StatusCancelled, "cancelled by user", "task.cancel", func(s domain.TaskStatus) error {
		if s.Terminal() {
			return fmt.Errorf("%w: task is already %s", ErrInvalidState, s)
		}
		return nil
	})
}

// Complete records that the user considers the work done: an interactive agent that
// finished its turn is closed and the task becomes COMPLETED. Cancel is for abandoned work.
func (m *Manager) Complete(ctx context.Context, id, actor string) (domain.Task, error) {
	return m.end(ctx, id, actor, domain.StatusCompleted, "marked done by user", "task.complete", func(s domain.TaskStatus) error {
		if s != domain.StatusWaitingForInput {
			return fmt.Errorf("%w: only a task waiting for your input can be marked done (task is %s)", ErrInvalidState, s)
		}
		return nil
	})
}

// closeDelay is how long a cancelled agent gets after Ctrl+C before its session closes.
var closeDelay = 3 * time.Second // var: tests shorten it

// end moves a task to a final state chosen by the user and closes its agent session.
func (m *Manager) end(ctx context.Context, id, actor string, to domain.TaskStatus, reason, action string, allowed func(domain.TaskStatus) error) (domain.Task, error) {
	m.mu.Lock()
	t, err := m.Get(ctx, id)
	if err != nil {
		m.mu.Unlock()
		return t, err
	}
	if err := allowed(t.Status); err != nil {
		m.mu.Unlock()
		return t, err
	}
	wasActive := t.Status.Active()
	if err := m.transitionLocked(ctx, &t, to, reason, TransitionFacts{}); err != nil {
		m.mu.Unlock()
		return t, err
	}
	m.mu.Unlock()
	m.d.Audit.Record(ctx, actor, action, t.ID, "")
	m.d.Approvals.CancelForTask(ctx, t.ID, reason)
	if wasActive {
		if s, err := m.Session(ctx, t.SessionID); err == nil {
			_ = m.d.Runner.SendKeys(s.TmuxSession, "C-c")
			bg := context.WithoutCancel(ctx)
			go func(s domain.AgentSession) {
				time.Sleep(closeDelay)
				m.closeSession(s)
				m.d.Sessions.SetState(bg, s.ID, domain.SessionEnded, m.d.Now())
			}(s)
		}
	}
	m.schedule(ctx)
	return t, nil
}

// Resume continues a finished task's provider session in a new terminal session. When
// the agent never started a conversation (no session id was confirmed), it starts the
// task again in a new session instead.
func (m *Manager) Resume(ctx context.Context, id, actor string) (domain.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.Get(ctx, id)
	if err != nil {
		return t, err
	}
	prov, err := m.d.Providers.Get(t.Provider)
	if err != nil {
		return t, err
	}
	if t.ProviderSessionID != "" && !prov.Capabilities().Resume {
		return t, fmt.Errorf("%w: %s", agent.ErrUnsupported, "resume")
	}
	if !t.Status.Terminal() {
		return t, fmt.Errorf("%w: the agent is still active; open its terminal instead", ErrInvalidState)
	}
	if m.wtBusy[id] {
		return t, ErrWorktreeBusy
	}
	if ok, why := m.d.Providers.Detect(prov); !ok {
		return t, fmt.Errorf("provider %s is not available: %s", t.Provider, why)
	}
	if m.activeCount(ctx) >= int64(m.opt.MaxConcurrent) {
		return t, fmt.Errorf("all %d task slots are busy; try again when a task finishes", m.opt.MaxConcurrent)
	}
	if old, err := m.Session(ctx, t.SessionID); err == nil {
		m.closeSession(old)
		m.d.Sessions.SetState(ctx, old.ID, domain.SessionEnded, m.d.Now())
	}
	m.d.Audit.Record(ctx, actor, "task.resume", t.ID, nonEmpty(t.ProviderSessionID, "new session"))
	return t, m.launchLocked(ctx, &t, t.ProviderSessionID)
}

// Session loads an agent session record.
func (m *Manager) Session(ctx context.Context, id string) (domain.AgentSession, error) {
	if id == "" {
		return domain.AgentSession{}, errors.New("task has no terminal session")
	}
	s, ok, err := m.d.Sessions.Get(ctx, id)
	if err != nil || !ok {
		return s, errors.New("session not found")
	}
	return s, nil
}

// Sessions lists agent sessions, newest first.
func (m *Manager) Sessions(ctx context.Context, activeOnly bool) ([]domain.AgentSession, error) {
	return m.d.Sessions.List(ctx, activeOnly, 200)
}

// SessionStatus combines the stored record with live terminal facts.
type SessionStatus struct {
	domain.AgentSession
	Alive         bool
	Exists        bool
	Attached      int
	AttachCommand string
}

// LiveSession inspects a session in its terminal.
func (m *Manager) LiveSession(ctx context.Context, id string) (SessionStatus, error) {
	s, err := m.Session(ctx, id)
	if err != nil {
		return SessionStatus{}, err
	}
	st, err := m.d.Runner.State(s.TmuxSession)
	if err != nil {
		return SessionStatus{}, err
	}
	return SessionStatus{AgentSession: s, Exists: st.Exists, Alive: st.Exists && !st.Dead, Attached: st.Attached,
		AttachCommand: m.d.Runner.AttachCommand(s.TmuxSession)}, nil
}

// Output returns the session's terminal content. When the terminal session is gone it
// returns the final screen saved when the session was closed, or, if none was saved
// (the session vanished on its own), the persisted output log with its terminal
// control sequences removed.
func (m *Manager) Output(ctx context.Context, sessionID string, lines int, ansi bool) (string, bool, error) {
	s, err := m.Session(ctx, sessionID)
	if err != nil {
		return "", false, err
	}
	out, err := m.d.Runner.Capture(s.TmuxSession, lines, ansi)
	if err == nil {
		return out, true, nil
	}
	if !errors.Is(err, terminal.ErrNoSession) {
		return "", false, err
	}
	var text string
	if screen, serr := os.ReadFile(screenPath(s)); serr == nil {
		text = terminal.CleanTerminalLog(string(screen), ansi) // keeps its layout; drops colours unless ansi
	} else if raw, rerr := os.ReadFile(s.LogPath); rerr == nil {
		text = terminal.CleanTerminalLog(string(raw), ansi)
	} else {
		return "", false, errors.New("terminal session has ended and no output log was kept")
	}
	parts := strings.Split(text, "\n")
	if lines > 0 && len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return strings.Join(parts, "\n"), false, nil
}

// textKeysPause separates typed text from the keys that follow it. TUIs such as Codex
// treat a key arriving within the same input burst as part of a paste, so an Enter sent
// right after the text is swallowed and the prompt is never submitted (codex-cli 0.172.0
// dropped it every time with no pause and accepted it from 20 ms on).
const textKeysPause = 150 * time.Millisecond

// SendInput types text and/or named keys into an active session.
func (m *Manager) SendInput(ctx context.Context, sessionID, text string, keys []string, actor string) error {
	s, err := m.Session(ctx, sessionID)
	if err != nil {
		return err
	}
	st, err := m.d.Runner.State(s.TmuxSession)
	if err != nil {
		return err
	}
	if !st.Exists || st.Dead {
		return errors.New("the terminal session is not running")
	}
	if len(text) > 8192 {
		return errors.New("input is too long (max 8192 characters)")
	}
	for _, k := range keys {
		if !terminal.ValidKey(k) {
			return fmt.Errorf("key %q is not allowed", k)
		}
	}
	if err := m.d.Runner.SendText(s.TmuxSession, text); err != nil {
		return err
	}
	if text != "" && len(keys) > 0 {
		time.Sleep(textKeysPause)
	}
	if err := m.d.Runner.SendKeys(s.TmuxSession, keys...); err != nil {
		return err
	}
	m.d.Audit.Record(ctx, actor, "terminal.input", s.ID, fmt.Sprintf("chars=%d keys=%v", len(text), keys))
	return nil
}

// replyMax caps, in characters, a quick reply typed into a waiting task.
const replyMax = 2000

// Reply types a one-line answer plus Enter into an interactive task that is waiting for
// input. Unlike SendInput it checks the task first: an Inbox item can be stale, and text
// typed into an agent that is working again would land in the middle of its turn. Newlines
// become spaces, because each one would press Enter and submit the answer early. It returns
// the task as found, so a caller can report the current status on ErrNotWaiting.
func (m *Manager) Reply(ctx context.Context, taskID, text, actor string) (domain.Task, error) {
	t, err := m.Get(ctx, taskID)
	if err != nil {
		return t, err
	}
	if t.Mode != agent.ModeInteractive || t.Status != domain.StatusWaitingForInput {
		return t, fmt.Errorf("%w (task is %s)", ErrNotWaiting, t.Status)
	}
	// Control characters (newline, Escape, Ctrl-C, Tab…) would act as keys in the agent's
	// terminal; the reply stays plain text on one line.
	text = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, strings.ReplaceAll(text, "\r\n", "\n")))
	n := utf8.RuneCountInString(text)
	if n == 0 || n > replyMax {
		return t, fmt.Errorf("a reply must be 1–%d characters (got %d)", replyMax, n)
	}
	if err := m.SendInput(ctx, t.SessionID, text, []string{"Enter"}, actor); err != nil {
		return t, err
	}
	m.d.Audit.Record(ctx, actor, "task.reply", t.ID, fmt.Sprintf("chars=%d", n))
	// The question is answered: its inbox entries no longer need attention.
	if err := m.d.Inbox.MarkWaitingInputRead(ctx, t.ID); err != nil {
		m.d.Log.Warn("reply sent but its inbox entries were not marked read", "task", t.ID, "err", err)
	}
	return t, nil
}

// Resize changes a session's terminal size.
func (m *Manager) Resize(ctx context.Context, sessionID string, cols, rows int) error {
	s, err := m.Session(ctx, sessionID)
	if err != nil {
		return err
	}
	return m.d.Runner.Resize(s.TmuxSession, cols, rows)
}

// FindByPrefix resolves a full task ID or a unique prefix of at least 8 characters.
func (m *Manager) FindByPrefix(ctx context.Context, prefix string) (domain.Task, error) {
	prefix = strings.ToLower(strings.TrimSpace(prefix))
	if len(prefix) < 8 {
		return domain.Task{}, errors.New("task id must have at least 8 characters")
	}
	ts, err := m.d.Tasks.WithIDPrefix(ctx, prefix, 2)
	if err != nil {
		return domain.Task{}, err
	}
	switch len(ts) {
	case 0:
		return domain.Task{}, ErrNotFound
	case 1:
		return ts[0], nil
	default:
		return domain.Task{}, errors.New("task id prefix is ambiguous; use more characters")
	}
}

// ActiveSessionCount counts managed terminal sessions whose agent is still running.
func (m *Manager) ActiveSessionCount() int {
	names, err := m.d.Runner.List(m.opt.SessionPrefix)
	if err != nil {
		return 0
	}
	n := 0
	for _, name := range names {
		if st, err := m.d.Runner.State(name); err == nil && st.Exists && !st.Dead {
			n++
		}
	}
	return n
}

// RunningTaskCount counts tasks occupying an execution slot.
func (m *Manager) RunningTaskCount() int { return int(m.activeCount(context.Background())) }

// MaxConcurrent is the configured slot count.
func (m *Manager) MaxConcurrent() int { return m.opt.MaxConcurrent }
