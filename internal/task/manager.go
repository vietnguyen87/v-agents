// Package task is the Task Manager: it owns task creation, the lifecycle state
// machine, execution in persistent tmux sessions, cancellation, resume and
// recovery after a daemon restart. Terminal client connections never change task
// state; only agent process facts and provider hook events do.
package task

import (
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
	"gorm.io/gorm"

	"personal-ai-workspace/internal/agent"
	"personal-ai-workspace/internal/agent/hookclient"
	"personal-ai-workspace/internal/approval"
	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/security"
	"personal-ai-workspace/internal/session"
	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/usage"
	"personal-ai-workspace/internal/workspace"
)

var (
	ErrNotFound         = errors.New("task not found")
	ErrInvalidState     = errors.New("operation not allowed in the task's current state")
	ErrHookUnauthorized = errors.New("hook token does not match the task")
	// ErrNotWaiting means a reply arrived for a task that is no longer waiting for input.
	ErrNotWaiting = fmt.Errorf("%w: the task is no longer waiting for your input", ErrInvalidState)
)

// transitions is the lifecycle state machine. Resume re-enters RUNNING from a
// finished state.
var transitions = map[storage.TaskStatus][]storage.TaskStatus{
	storage.StatusCreated:            {storage.StatusQueued, storage.StatusRunning, storage.StatusCancelled, storage.StatusFailed},
	storage.StatusQueued:             {storage.StatusRunning, storage.StatusCancelled, storage.StatusFailed},
	storage.StatusRunning:            {storage.StatusWaitingForInput, storage.StatusWaitingForApproval, storage.StatusCompleted, storage.StatusFailed, storage.StatusCancelled},
	storage.StatusWaitingForInput:    {storage.StatusRunning, storage.StatusWaitingForApproval, storage.StatusCompleted, storage.StatusFailed, storage.StatusCancelled},
	storage.StatusWaitingForApproval: {storage.StatusRunning, storage.StatusWaitingForInput, storage.StatusCompleted, storage.StatusFailed, storage.StatusCancelled},
	storage.StatusCompleted:          {storage.StatusRunning},
	storage.StatusFailed:             {storage.StatusRunning},
	storage.StatusCancelled:          {storage.StatusRunning},
}

// CanTransition reports whether from -> to is a legal lifecycle step.
func CanTransition(from, to storage.TaskStatus) bool {
	for _, s := range transitions[from] {
		if s == to {
			return true
		}
	}
	return false
}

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

// Manager implements the task lifecycle.
type Manager struct {
	db        *gorm.DB
	bus       *event.Bus
	reg       *agent.Registry
	tmux      *session.Tmux
	ws        *workspace.Manager
	approvals *approval.Manager
	usage     *usage.Tracker
	audit     *security.Auditor
	log       *slog.Logger
	opt       Options

	mu          sync.Mutex      // serialises state changes and scheduling
	wtBusy      map[string]bool // task ID -> its worktree is being inspected or removed (under mu)
	transcripts sync.Map        // task ID -> provider transcript path reported by hooks
	hooked      sync.Map        // session ID -> true once any hook arrived from that session
	prompts     sync.Map        // session ID -> kind of the startup prompt currently announced

	rolloutMu      sync.Mutex       // serialises transcript command reads
	rolloutOffsets map[string]int64 // "taskID|transcript path" -> offset read so far (under rolloutMu)
}

func NewManager(db *gorm.DB, bus *event.Bus, reg *agent.Registry, tmux *session.Tmux, ws *workspace.Manager,
	approvals *approval.Manager, usage *usage.Tracker, audit *security.Auditor, log *slog.Logger, opt Options) *Manager {
	if opt.PollInterval == 0 {
		opt.PollInterval = 2 * time.Second
	}
	return &Manager{db: db, bus: bus, reg: reg, tmux: tmux, ws: ws, approvals: approvals, usage: usage, audit: audit, log: log, opt: opt}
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
func (m *Manager) Create(req CreateRequest, actor string) (storage.Task, error) {
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || len(req.Title) > 200 {
		return storage.Task{}, errors.New("title must be 1-200 characters")
	}
	if len(req.Description) > 20000 {
		return storage.Task{}, errors.New("description is too long (max 20000 characters)")
	}
	if req.Category == "" {
		req.Category = "coding"
	}
	if !workspace.ValidCategory(req.Category) {
		return storage.Task{}, fmt.Errorf("unknown category %q (allowed: %s)", req.Category, strings.Join(workspace.Categories, ", "))
	}
	if req.Provider == "" {
		req.Provider = m.opt.DefaultProvider
	}
	prov, err := m.reg.Get(req.Provider)
	if err != nil {
		return storage.Task{}, err
	}
	if req.Mode == "" {
		req.Mode = agent.ModeInteractive
	}
	if !agent.SupportsMode(prov, req.Mode) {
		return storage.Task{}, fmt.Errorf("provider %s does not support mode %q", req.Provider, req.Mode)
	}
	switch req.Isolation {
	case "", "auto", "worktree", "none":
	default:
		return storage.Task{}, errors.New("isolation must be auto, worktree or none")
	}
	req.BranchFrom = strings.TrimSpace(req.BranchFrom)

	var repoID, repoName, repoPath, dir string
	if req.RepositoryID != "" {
		repo, err := m.ws.FindRepository(req.RepositoryID)
		if err != nil {
			return storage.Task{}, err
		}
		repoID, repoName, repoPath, dir = repo.ID, repo.Name, repo.Path, repo.Path
		if req.WorkingDir != "" {
			sub := req.WorkingDir
			if !filepath.IsAbs(sub) {
				sub = filepath.Join(repo.Path, sub)
			}
			real, err := m.ws.Guard().Check(sub)
			if err != nil {
				return storage.Task{}, err
			}
			if real != repo.Path && !strings.HasPrefix(real, repo.Path+string(filepath.Separator)) {
				return storage.Task{}, errors.New("working directory must be inside the repository")
			}
			dir = real
		}
	} else {
		if req.WorkingDir == "" {
			return storage.Task{}, errors.New("choose a repository or a working directory")
		}
		real, err := m.ws.Guard().Check(req.WorkingDir)
		if err != nil {
			return storage.Task{}, err
		}
		dir = real
		if workspace.IsGitRepo(real) {
			if top, err := workspace.Git(real, "rev-parse", "--show-toplevel"); err == nil {
				repoPath = strings.TrimSpace(top)
			}
		}
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		return storage.Task{}, fmt.Errorf("working directory %s is not a directory", dir)
	}
	if req.Isolation == "" {
		// A default never refuses a task: outside a git repository a worktree default falls
		// back to auto, the value such tasks always had (nothing to isolate there).
		if req.Isolation = m.DefaultIsolation(repoName); req.Isolation == "worktree" && repoPath == "" {
			req.Isolation = "auto"
		}
	} else if req.Isolation == "worktree" && repoPath == "" {
		return storage.Task{}, errors.New("worktree isolation needs a git repository")
	}
	if req.BranchFrom != "" {
		// Only a new worktree can start elsewhere: "auto" may still run in the main checkout.
		if req.Isolation != "worktree" {
			return storage.Task{}, errors.New("branch from needs worktree isolation (the main checkout keeps what it has checked out)")
		}
		// A remote ref only has to exist locally now; launch fetches it first.
		resolve, _, _, err := workspace.StartRef(repoPath, req.BranchFrom)
		if err == nil {
			_, err = workspace.ResolveStart(repoPath, resolve)
		}
		if err != nil {
			return storage.Task{}, fmt.Errorf("branch from: %w", err)
		}
	}
	now := time.Now().UTC()
	t := storage.Task{
		ID: uuid.NewString(), Title: req.Title, Description: req.Description,
		RepositoryID: repoID, RepoPath: repoPath, WorkingDir: dir, Branch: workspace.CurrentBranch(dir),
		Provider: req.Provider, Category: req.Category, Mode: req.Mode, Isolation: req.Isolation, BaseRef: req.BranchFrom,
		Status: storage.StatusCreated, CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	}
	if err := m.db.Create(&t).Error; err != nil {
		return t, err
	}
	m.audit.Record(actor, "task.create", t.ID, fmt.Sprintf("provider=%s category=%s dir=%s isolation=%s base_ref=%s",
		t.Provider, t.Category, t.WorkingDir, t.Isolation, t.BaseRef))
	m.bus.Publish(event.Event{Type: event.TaskCreated, Source: "task-manager", TaskID: t.ID,
		Message: "Task created: " + t.Title, Payload: map[string]any{"status": t.Status, "provider": t.Provider}})
	if req.Start {
		return m.Start(t.ID, actor)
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

// Get loads a task.
func (m *Manager) Get(id string) (storage.Task, error) {
	var t storage.Task
	if err := m.db.First(&t, "id = ?", id).Error; err != nil {
		return t, ErrNotFound
	}
	return t, nil
}

// ByIDs returns the listed tasks, archived ones included, keyed by id. Unknown ids are absent.
func (m *Manager) ByIDs(ids []string) (map[string]storage.Task, error) {
	out := map[string]storage.Task{}
	if len(ids) == 0 {
		return out, nil
	}
	var ts []storage.Task
	if err := m.db.Where("id IN ?", ids).Find(&ts).Error; err != nil {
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
	ActiveOnly      bool
	Limit           int
}

// List returns tasks, most recently active first.
func (m *Manager) List(f ListFilter) ([]storage.Task, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 200
	}
	tx := m.db.Model(&storage.Task{})
	if !f.IncludeArchived {
		tx = tx.Where("archived = ?", false)
	}
	if f.Status != "" {
		tx = tx.Where("status = ?", f.Status)
	}
	if f.ActiveOnly {
		tx = tx.Where("status IN ?", []storage.TaskStatus{storage.StatusQueued, storage.StatusRunning, storage.StatusWaitingForInput, storage.StatusWaitingForApproval})
	}
	var out []storage.Task
	return out, tx.Order("last_activity_at DESC").Limit(f.Limit).Find(&out).Error
}

// Counts returns the number of tasks per status (non-archived).
func (m *Manager) Counts() map[storage.TaskStatus]int64 {
	type row struct {
		Status storage.TaskStatus
		N      int64
	}
	var rows []row
	m.db.Model(&storage.Task{}).Select("status, COUNT(*) AS n").Where("archived = ?", false).Group("status").Scan(&rows)
	out := map[storage.TaskStatus]int64{}
	for _, r := range rows {
		out[r.Status] = r.N
	}
	return out
}

func (m *Manager) activeCount() int64 {
	var n int64
	m.db.Model(&storage.Task{}).Where("status IN ?", []storage.TaskStatus{storage.StatusRunning, storage.StatusWaitingForInput, storage.StatusWaitingForApproval}).Count(&n)
	return n
}

// transitionLocked moves a task to a new state, persisting and announcing it.
// Callers hold m.mu.
func (m *Manager) transitionLocked(t *storage.Task, to storage.TaskStatus, reason string, extra map[string]any) error {
	if t.Status == to && extra == nil {
		return nil
	}
	if t.Status != to && !CanTransition(t.Status, to) {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidState, t.Status, to)
	}
	now := time.Now().UTC()
	updates := map[string]any{"status": to, "status_reason": reason, "updated_at": now, "last_activity_at": now}
	for k, v := range extra {
		updates[k] = v
	}
	if to.Terminal() {
		updates["finished_at"] = now
		m.hooked.Delete(t.SessionID)
		m.prompts.Delete(t.SessionID)
	}
	if err := m.db.Model(&storage.Task{}).Where("id = ?", t.ID).Updates(updates).Error; err != nil {
		return err
	}
	from := t.Status
	if err := m.db.First(t, "id = ?", t.ID).Error; err != nil {
		return err
	}
	if from != to {
		m.audit.Record("task-manager", "task.transition", t.ID, fmt.Sprintf("%s -> %s %s", from, to, reason))
		m.bus.Publish(event.Event{Type: event.TaskStatusChanged, Source: "task-manager", TaskID: t.ID, SessionID: t.SessionID,
			Message: fmt.Sprintf("%s: %s → %s", t.Title, from, to), Payload: map[string]any{"from": from, "to": to, "reason": reason}})
	}
	return nil
}

// Start launches a CREATED task, or queues it when all slots are busy.
func (m *Manager) Start(id, actor string) (storage.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.Get(id)
	if err != nil {
		return t, err
	}
	if t.Status != storage.StatusCreated {
		return t, fmt.Errorf("%w: only CREATED tasks can be started (task is %s); use resume for finished tasks", ErrInvalidState, t.Status)
	}
	if m.wtBusy[id] {
		return t, ErrWorktreeBusy
	}
	prov, err := m.reg.Get(t.Provider)
	if err != nil {
		return t, err
	}
	if ok, why := m.reg.Detect(prov); !ok {
		return t, fmt.Errorf("provider %s is not available: %s", t.Provider, why)
	}
	m.audit.Record(actor, "task.start", t.ID, "")
	if m.activeCount() >= int64(m.opt.MaxConcurrent) {
		err := m.transitionLocked(&t, storage.StatusQueued, fmt.Sprintf("waiting for a free slot (max %d concurrent tasks)", m.opt.MaxConcurrent), nil)
		return t, err
	}
	return t, m.launchLocked(&t, "")
}

// launchLocked prepares isolation and context, starts the tmux session and marks
// the task RUNNING. On failure the task is marked FAILED.
func (m *Manager) launchLocked(t *storage.Task, resumeID string) error {
	fail := func(err error) error {
		m.transitionLocked(t, storage.StatusFailed, "launch failed: "+err.Error(), nil)
		m.bus.Publish(event.Event{Type: event.AgentFailed, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID,
			Message: fmt.Sprintf("%s could not start: %s", t.Title, err)})
		return err
	}
	prov, err := m.reg.Get(t.Provider)
	if err != nil {
		return fail(err)
	}
	taskDir := filepath.Join(m.opt.TasksDir, t.ID)
	if err := os.MkdirAll(taskDir, 0o700); err != nil {
		return fail(err)
	}
	if err := m.restoreWorktreeLocked(t); err != nil {
		return fail(err)
	}
	dir := t.WorkingDir
	extra := map[string]any{}
	if t.WorktreePath == "" && t.RepoPath != "" && m.needsWorktree(*t) {
		start, warning, err := m.startPoint(*t)
		if err != nil {
			return fail(err)
		}
		wt, branch, err := m.ws.CreateWorktree(t.RepoPath, t.ID, start)
		if err != nil {
			return fail(err)
		}
		rel, _ := filepath.Rel(t.RepoPath, t.WorkingDir)
		dir = filepath.Join(wt, rel)
		// Saved now, not with the RUNNING transition: a later launch failure must not lose
		// track of a worktree and branch that exist (a re-launch would then try to create
		// the branch again).
		if err := m.db.Model(&storage.Task{}).Where("id = ?", t.ID).
			Updates(map[string]any{"worktree_path": wt, "branch": branch, "working_dir": dir}).Error; err != nil {
			return fail(err)
		}
		t.WorktreePath, t.Branch, t.WorkingDir = wt, branch, dir
		m.prepareWorktree(*t)
		if warning != nil {
			m.bus.Publish(*warning)
		}
	}
	// The first launch records where the work tree started (the empty tree in a repository
	// without commits); resume and restart keep it, so the task's diff covers everything the
	// agent did across sessions. Tasks first launched before this was recorded keep an empty
	// base and fall back to their branch start at diff time.
	if t.StartedAt == nil && t.BaseCommit == "" && workspace.IsGitRepo(dir) {
		base, err := workspace.HeadCommit(dir)
		if err != nil {
			base = workspace.EmptyTree(dir)
		}
		t.BaseCommit = base
		extra["base_commit"] = base
	}
	hookToken := security.NewSecret("hook_")
	launch, err := prov.Launch(agent.LaunchRequest{
		TaskID: t.ID, Prompt: m.promptFor(*t, resumeID), WorkingDir: dir, Mode: t.Mode, TaskDir: taskDir,
		ResumeSessionID: resumeID, ApprovalTimeout: m.approvals.Timeout(),
		HookCommand: func(ev string) string {
			return session.ShellQuote(m.opt.HostdPath) + " hook --provider " + t.Provider + " --event " + ev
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
	sess := storage.AgentSession{ID: uuid.NewString(), TaskID: t.ID, Provider: t.Provider, ProviderSessionID: launch.ProviderSessionID,
		WorkingDir: dir, State: storage.SessionActive, CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	sess.TmuxSession = m.opt.SessionPrefix + sess.ID[:8]
	sess.LogPath = filepath.Join(taskDir, sess.ID[:8]+".log")
	env := map[string]string{hookclient.EnvURL: m.opt.HookURL, hookclient.EnvToken: hookToken, hookclient.EnvTaskID: t.ID}
	for k, v := range launch.Env {
		env[k] = v
	}
	specPath := filepath.Join(taskDir, "launch-"+sess.ID[:8]+".json")
	spec := session.LaunchSpec{Argv: launch.Argv, Env: env, Dir: dir, Headless: launch.Headless}
	if launch.Headless {
		spec.LogPath = jsonLogPath(sess)
	}
	if err := session.WriteSpec(specPath, spec); err != nil {
		return fail(err)
	}
	if err := m.db.Create(&sess).Error; err != nil {
		return fail(err)
	}
	if err := m.tmux.Start(sess.TmuxSession, dir, []string{m.opt.HostdPath, "run-agent", "--spec", specPath}); err != nil {
		os.Remove(specPath)
		m.db.Model(&sess).Updates(map[string]any{"state": storage.SessionEnded, "ended_at": time.Now().UTC()})
		return fail(err)
	}
	if err := m.tmux.PipeTo(sess.TmuxSession, sess.LogPath); err != nil {
		m.log.Warn("pipe-pane failed; output log unavailable", "session", sess.TmuxSession, "err", err)
	}
	now := time.Now().UTC()
	extra["session_id"] = sess.ID
	// Only a resumed id is known to exist. A new session's id is recorded when the agent
	// proves the conversation exists (its first hook, or the headless log at exit): an id
	// assigned at launch is not enough, because Claude can exit at its workspace-trust
	// screen before creating the conversation, and resuming that id then fails.
	extra["provider_session_id"] = resumeID
	extra["hook_token_hash"] = security.HashSecret(hookToken)
	extra["exit_code"] = nil
	extra["finished_at"] = nil
	extra["archived"] = false
	if t.StartedAt == nil {
		extra["started_at"] = now
	}
	reason := "agent started"
	if resumeID != "" {
		reason = "agent resumed session " + resumeID
	} else if t.StartedAt != nil {
		reason = "agent restarted in a new session (no earlier conversation to resume)"
	}
	if err := m.transitionLocked(t, storage.StatusRunning, reason, extra); err != nil {
		return err
	}
	m.bus.Publish(event.Event{Type: event.AgentStarted, Source: t.Provider, TaskID: t.ID, SessionID: sess.ID,
		Message: fmt.Sprintf("%s started: %s", displayName(prov), t.Title),
		Payload: map[string]any{"tmux_session": sess.TmuxSession, "mode": t.Mode, "resumed": resumeID != ""}})
	return nil
}

func jsonLogPath(s storage.AgentSession) string {
	return strings.TrimSuffix(s.LogPath, ".log") + ".jsonl"
}

// screenPath is where the last rendered screen of a closed session is kept.
func screenPath(s storage.AgentSession) string {
	return strings.TrimSuffix(s.LogPath, ".log") + ".screen.txt"
}

// snapshotLines is how much scrollback is kept with the final screen; it matches
// the largest output request the API accepts.
const snapshotLines = 10000

// closeSession saves the session's final rendered screen (with scrollback and
// colours) and then kills it. The raw output log only holds the drawing commands of
// full-screen agents, so this snapshot is what Output shows once tmux is gone.
func (m *Manager) closeSession(s storage.AgentSession) {
	if screen, err := m.tmux.Capture(s.TmuxSession, snapshotLines, true); err == nil && s.LogPath != "" {
		if err := os.WriteFile(screenPath(s), []byte(screen), 0o600); err != nil {
			m.log.Warn("could not save final terminal screen", "session", s.TmuxSession, "err", err)
		}
	}
	_ = m.tmux.Kill(s.TmuxSession) // the raw output log stays on disk as a fallback
}

func displayName(p agent.Provider) string { return p.Capabilities().DisplayName }

func (m *Manager) promptFor(t storage.Task, resumeID string) string {
	if resumeID != "" {
		return "" // a resumed session continues its own context; the user types next steps
	}
	return workspace.BuildPrompt(t)
}

// needsWorktree decides isolation: always for "worktree", and for "auto" when
// another active task already works in the same repository.
func (m *Manager) needsWorktree(t storage.Task) bool {
	switch t.Isolation {
	case "worktree":
		return true
	case "none":
		return false
	}
	var n int64
	m.db.Model(&storage.Task{}).Where("id <> ? AND repo_path = ? AND worktree_path = '' AND status IN ?", t.ID, t.RepoPath,
		[]storage.TaskStatus{storage.StatusRunning, storage.StatusWaitingForInput, storage.StatusWaitingForApproval}).Count(&n)
	return n > 0
}

// Cancel stops a task. Active agents get Ctrl+C, then their session is closed.
func (m *Manager) Cancel(id, actor string) (storage.Task, error) {
	return m.end(id, actor, storage.StatusCancelled, "cancelled by user", "task.cancel", func(s storage.TaskStatus) error {
		if s.Terminal() {
			return fmt.Errorf("%w: task is already %s", ErrInvalidState, s)
		}
		return nil
	})
}

// Complete records that the user considers the work done: an interactive agent that
// finished its turn is closed and the task becomes COMPLETED. Cancel is for abandoned work.
func (m *Manager) Complete(id, actor string) (storage.Task, error) {
	return m.end(id, actor, storage.StatusCompleted, "marked done by user", "task.complete", func(s storage.TaskStatus) error {
		if s != storage.StatusWaitingForInput {
			return fmt.Errorf("%w: only a task waiting for your input can be marked done (task is %s)", ErrInvalidState, s)
		}
		return nil
	})
}

// end moves a task to a final state chosen by the user and closes its agent session.
func (m *Manager) end(id, actor string, to storage.TaskStatus, reason, action string, allowed func(storage.TaskStatus) error) (storage.Task, error) {
	m.mu.Lock()
	t, err := m.Get(id)
	if err != nil {
		m.mu.Unlock()
		return t, err
	}
	if err := allowed(t.Status); err != nil {
		m.mu.Unlock()
		return t, err
	}
	wasActive := t.Status.Active()
	if err := m.transitionLocked(&t, to, reason, nil); err != nil {
		m.mu.Unlock()
		return t, err
	}
	m.mu.Unlock()
	m.audit.Record(actor, action, t.ID, "")
	m.approvals.CancelForTask(t.ID, reason)
	if wasActive {
		if s, err := m.Session(t.SessionID); err == nil {
			_ = m.tmux.SendKeys(s.TmuxSession, "C-c")
			go func(s storage.AgentSession) {
				time.Sleep(3 * time.Second)
				m.closeSession(s)
				m.db.Model(&storage.AgentSession{}).Where("id = ?", s.ID).
					Updates(map[string]any{"state": storage.SessionEnded, "ended_at": time.Now().UTC(), "updated_at": time.Now().UTC()})
			}(s)
		}
	}
	m.schedule()
	return t, nil
}

// Resume continues a finished task's provider session in a new terminal session. When
// the agent never started a conversation (no session id was confirmed), it starts the
// task again in a new session instead.
func (m *Manager) Resume(id, actor string) (storage.Task, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	t, err := m.Get(id)
	if err != nil {
		return t, err
	}
	prov, err := m.reg.Get(t.Provider)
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
	if ok, why := m.reg.Detect(prov); !ok {
		return t, fmt.Errorf("provider %s is not available: %s", t.Provider, why)
	}
	if m.activeCount() >= int64(m.opt.MaxConcurrent) {
		return t, fmt.Errorf("all %d task slots are busy; try again when a task finishes", m.opt.MaxConcurrent)
	}
	if old, err := m.Session(t.SessionID); err == nil {
		m.closeSession(old)
		m.db.Model(&old).Updates(map[string]any{"state": storage.SessionEnded, "ended_at": time.Now().UTC()})
	}
	m.audit.Record(actor, "task.resume", t.ID, nonEmpty(t.ProviderSessionID, "new session"))
	return t, m.launchLocked(&t, t.ProviderSessionID)
}

// Session loads an agent session record.
func (m *Manager) Session(id string) (storage.AgentSession, error) {
	var s storage.AgentSession
	if id == "" {
		return s, errors.New("task has no terminal session")
	}
	if err := m.db.First(&s, "id = ?", id).Error; err != nil {
		return s, errors.New("session not found")
	}
	return s, nil
}

// Sessions lists agent sessions, newest first.
func (m *Manager) Sessions(activeOnly bool) ([]storage.AgentSession, error) {
	tx := m.db.Model(&storage.AgentSession{})
	if activeOnly {
		tx = tx.Where("state IN ?", []storage.SessionState{storage.SessionActive, storage.SessionExited})
	}
	var out []storage.AgentSession
	return out, tx.Order("created_at DESC").Limit(200).Find(&out).Error
}

// SessionStatus combines the stored record with live tmux facts.
type SessionStatus struct {
	storage.AgentSession
	Alive         bool   `json:"alive"`
	Exists        bool   `json:"exists"`
	Attached      int    `json:"attached_clients"`
	AttachCommand string `json:"attach_command"`
}

// LiveSession inspects a session in tmux.
func (m *Manager) LiveSession(id string) (SessionStatus, error) {
	s, err := m.Session(id)
	if err != nil {
		return SessionStatus{}, err
	}
	st, err := m.tmux.State(s.TmuxSession)
	if err != nil {
		return SessionStatus{}, err
	}
	return SessionStatus{AgentSession: s, Exists: st.Exists, Alive: st.Exists && !st.Dead, Attached: st.Attached,
		AttachCommand: m.tmux.AttachCommand(s.TmuxSession)}, nil
}

// Output returns the session's terminal content. When the tmux session is gone it
// returns the final screen saved when the session was closed, or, if none was saved
// (the session vanished on its own), the persisted output log with its terminal
// control sequences removed.
func (m *Manager) Output(sessionID string, lines int, ansi bool) (string, bool, error) {
	s, err := m.Session(sessionID)
	if err != nil {
		return "", false, err
	}
	out, err := m.tmux.Capture(s.TmuxSession, lines, ansi)
	if err == nil {
		return out, true, nil
	}
	if !errors.Is(err, session.ErrNoSession) {
		return "", false, err
	}
	var text string
	if screen, serr := os.ReadFile(screenPath(s)); serr == nil {
		text = session.CleanTerminalLog(string(screen), ansi) // keeps its layout; drops colours unless ansi
	} else if raw, rerr := os.ReadFile(s.LogPath); rerr == nil {
		text = session.CleanTerminalLog(string(raw), ansi)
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
func (m *Manager) SendInput(sessionID, text string, keys []string, actor string) error {
	s, err := m.Session(sessionID)
	if err != nil {
		return err
	}
	st, err := m.tmux.State(s.TmuxSession)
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
		if !session.ValidKey(k) {
			return fmt.Errorf("key %q is not allowed", k)
		}
	}
	if err := m.tmux.SendText(s.TmuxSession, text); err != nil {
		return err
	}
	if text != "" && len(keys) > 0 {
		time.Sleep(textKeysPause)
	}
	if err := m.tmux.SendKeys(s.TmuxSession, keys...); err != nil {
		return err
	}
	m.audit.Record(actor, "terminal.input", s.ID, fmt.Sprintf("chars=%d keys=%v", len(text), keys))
	return nil
}

// replyMax caps, in characters, a quick reply typed into a waiting task.
const replyMax = 2000

// Reply types a one-line answer plus Enter into an interactive task that is waiting for
// input. Unlike SendInput it checks the task first: an Inbox item can be stale, and text
// typed into an agent that is working again would land in the middle of its turn. Newlines
// become spaces, because each one would press Enter and submit the answer early. It returns
// the task as found, so a caller can report the current status on ErrNotWaiting.
func (m *Manager) Reply(taskID, text, actor string) (storage.Task, error) {
	t, err := m.Get(taskID)
	if err != nil {
		return t, err
	}
	if t.Mode != agent.ModeInteractive || t.Status != storage.StatusWaitingForInput {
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
	if err := m.SendInput(t.SessionID, text, []string{"Enter"}, actor); err != nil {
		return t, err
	}
	m.audit.Record(actor, "task.reply", t.ID, fmt.Sprintf("chars=%d", n))
	// The question is answered: its inbox entries no longer need attention.
	if err := m.db.Model(&storage.Notification{}).Where("task_id = ? AND type = ? AND read_at IS NULL", t.ID, event.AgentWaitingInput).
		Update("read_at", time.Now().UTC()).Error; err != nil {
		m.log.Warn("reply sent but its inbox entries were not marked read", "task", t.ID, "err", err)
	}
	return t, nil
}

// Resize changes a session's terminal size.
func (m *Manager) Resize(sessionID string, cols, rows int) error {
	s, err := m.Session(sessionID)
	if err != nil {
		return err
	}
	return m.tmux.Resize(s.TmuxSession, cols, rows)
}

// FindByPrefix resolves a full task ID or a unique prefix of at least 8 characters.
func (m *Manager) FindByPrefix(prefix string) (storage.Task, error) {
	prefix = strings.ToLower(strings.TrimSpace(prefix))
	if len(prefix) < 8 {
		return storage.Task{}, errors.New("task id must have at least 8 characters")
	}
	var ts []storage.Task
	if err := m.db.Where("id LIKE ?", prefix+"%").Limit(2).Find(&ts).Error; err != nil {
		return storage.Task{}, err
	}
	switch len(ts) {
	case 0:
		return storage.Task{}, ErrNotFound
	case 1:
		return ts[0], nil
	default:
		return storage.Task{}, errors.New("task id prefix is ambiguous; use more characters")
	}
}

// ActiveSessionCount counts managed tmux sessions whose agent is still running.
func (m *Manager) ActiveSessionCount() int {
	names, err := m.tmux.List(m.opt.SessionPrefix)
	if err != nil {
		return 0
	}
	n := 0
	for _, name := range names {
		if st, err := m.tmux.State(name); err == nil && st.Exists && !st.Dead {
			n++
		}
	}
	return n
}

// RunningTaskCount counts tasks occupying an execution slot.
func (m *Manager) RunningTaskCount() int { return int(m.activeCount()) }

// MaxConcurrent is the configured slot count.
func (m *Manager) MaxConcurrent() int { return m.opt.MaxConcurrent }
