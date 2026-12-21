package task

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/terminal"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

// Lifecycle runs what the user asks for: create, start, cancel, complete, resume and
// archive tasks, remove worktrees, type into sessions, and the queries behind the API.
type Lifecycle struct {
	*shared
	monitor *Monitor        // starts queued tasks when a slot frees up
	wtBusy  map[string]bool // task ID -> its worktree is being inspected or removed (under mu)
}

// SetHookURL updates the loopback URL once the listener is known.
func (lc *Lifecycle) SetHookURL(u string) { lc.opt.HookURL = u }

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
	// commit ("" = the repository's base_ref, else workspace.default_base_ref). Needs worktree
	// isolation.
	BranchFrom string `json:"branch_from"`
	// Model and Effort are passed to the agent at every launch ("" = the agent's default).
	// Effort must be one the provider lists in its capabilities.
	Model  string `json:"model"`
	Effort string `json:"effort"`
	Start  bool   `json:"start"`

	// AcceptanceCriteria say what "done" means: at most 10 lines, each 1-300 characters
	// after control characters become spaces and the ends are trimmed.
	AcceptanceCriteria []string `json:"acceptance_criteria"`
}

// Create validates and stores a task in CREATED (and starts it when asked).
func (lc *Lifecycle) Create(ctx context.Context, req CreateRequest, actor string) (domain.Task, error) {
	req.Title = strings.TrimSpace(req.Title)
	if req.Title == "" || len(req.Title) > 200 {
		return domain.Task{}, errors.New("title must be 1-200 characters")
	}
	if len(req.Description) > 20000 {
		return domain.Task{}, errors.New("description is too long (max 20000 characters)")
	}
	criteria, err := cleanCriteria(req.AcceptanceCriteria)
	if err != nil {
		return domain.Task{}, err
	}
	if req.Category == "" {
		req.Category = "coding"
	}
	if !workspace.ValidCategory(req.Category) {
		return domain.Task{}, fmt.Errorf("unknown category %q (allowed: %s)", req.Category, strings.Join(workspace.Categories, ", "))
	}
	if req.Provider == "" {
		req.Provider = lc.opt.DefaultProvider
	}
	prov, err := lc.d.Providers.Get(req.Provider)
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
	req.Model, req.Effort = strings.TrimSpace(req.Model), strings.TrimSpace(req.Effort)
	if err := checkModelEffort(prov.Capabilities(), req.Model, req.Effort); err != nil {
		return domain.Task{}, err
	}

	ws := lc.d.Workspace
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
		if req.Isolation = lc.DefaultIsolation(repoName); req.Isolation == "worktree" && repoPath == "" {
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
	now := lc.d.Now()
	t := domain.Task{
		ID: uuid.NewString(), Title: req.Title, Description: req.Description, AcceptanceCriteria: criteria,
		RepositoryID: repoID, RepoPath: repoPath, WorkingDir: dir, Branch: ws.CurrentBranch(dir),
		Provider: req.Provider, Category: req.Category, Mode: req.Mode, Isolation: req.Isolation, BaseRef: req.BranchFrom,
		Model: req.Model, Effort: req.Effort, Status: domain.StatusCreated, CreatedAt: now, UpdatedAt: now, LastActivityAt: now,
	}
	if err := lc.d.Tasks.Insert(ctx, t); err != nil {
		return t, err
	}
	lc.d.Audit.Record(ctx, actor, "task.create", t.ID, fmt.Sprintf("provider=%s category=%s dir=%s isolation=%s base_ref=%s model=%s effort=%s criteria=%d",
		t.Provider, t.Category, t.WorkingDir, t.Isolation, t.BaseRef, t.Model, t.Effort, len(t.AcceptanceCriteria)))
	lc.d.Events.Publish(ctx, event.Draft{Type: event.TaskCreated, Source: "task-manager", TaskID: t.ID,
		Message: "Task created: " + t.Title, Payload: map[string]any{"status": t.Status, "provider": t.Provider}})
	if req.Start {
		return lc.Start(ctx, t.ID, actor)
	}
	return t, nil
}

// Limits on a task's acceptance criteria: how many, and the longest one in characters.
const (
	maxCriteria     = 10
	maxCriterionLen = 300
)

// cleanCriteria turns control characters (newlines and tabs included) into spaces, trims
// each criterion and refuses an empty or too long one, or more than maxCriteria. Each
// stays a single line, so the prompt's numbered list cannot be broken. None = nil.
func cleanCriteria(in []string) ([]string, error) {
	if len(in) > maxCriteria {
		return nil, fmt.Errorf("at most %d acceptance criteria (got %d)", maxCriteria, len(in))
	}
	var out []string
	for i, c := range in {
		c = strings.TrimSpace(strings.Map(func(r rune) rune {
			if unicode.IsControl(r) {
				return ' '
			}
			return r
		}, c))
		if n := utf8.RuneCountInString(c); n == 0 || n > maxCriterionLen {
			return nil, fmt.Errorf("acceptance criterion %d must be 1-%d characters", i+1, maxCriterionLen)
		}
		out = append(out, c)
	}
	return out, nil
}

// maxOptionLen is the longest model or effort value a task accepts, in characters.
const maxOptionLen = 100

// checkModelEffort refuses a model or effort the provider does not take, and any value the
// agent CLI could misread: too long, with spaces or control characters, or starting with
// "-" (read as an option). Values reach the CLI as one argv element, never through a shell.
func checkModelEffort(caps agent.Capabilities, model, effort string) error {
	for _, f := range []struct{ name, v string }{{"model", model}, {"effort", effort}} {
		if f.v == "" {
			continue
		}
		if utf8.RuneCountInString(f.v) > maxOptionLen || strings.HasPrefix(f.v, "-") ||
			strings.IndexFunc(f.v, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 || !utf8.ValidString(f.v) {
			return fmt.Errorf("%s must be 1-%d characters without spaces or control characters and must not start with \"-\"", f.name, maxOptionLen)
		}
	}
	if model != "" && !caps.Model {
		return fmt.Errorf("provider %s does not take a model", caps.Provider)
	}
	if effort != "" && !caps.TakesEffort(effort) {
		if len(caps.Efforts) == 0 {
			return fmt.Errorf("provider %s does not take an effort", caps.Provider)
		}
		return fmt.Errorf("provider %s does not take effort %q (allowed: %s)", caps.Provider, effort, strings.Join(caps.Efforts, ", "))
	}
	return nil
}

// DefaultIsolation is the isolation a task in the named repository gets when it does not
// choose: the repository's configured override, else the configured default, else auto.
func (lc *Lifecycle) DefaultIsolation(repoName string) string {
	if v := lc.opt.RepoIsolation[repoName]; v != "" {
		return v
	}
	if lc.opt.DefaultIsolation != "" {
		return lc.opt.DefaultIsolation
	}
	return "auto"
}

// DefaultBaseRef is where a new worktree of a task in the named repository starts when the
// task names no start point: the repository's configured base_ref, else the configured
// default ("": the main checkout's HEAD).
func (lc *Lifecycle) DefaultBaseRef(repoName string) string {
	if v := lc.opt.RepoBaseRef[repoName]; v != "" {
		return v
	}
	return lc.opt.DefaultBaseRef
}

// repoNameOf is the registered name of the task's repository, or "" when the task did not
// choose one or it is no longer registered (then workspace defaults apply).
func (s *shared) repoNameOf(ctx context.Context, t domain.Task) string {
	if t.RepositoryID == "" {
		return ""
	}
	repo, err := s.d.Workspace.FindRepository(ctx, t.RepositoryID)
	if err != nil {
		return ""
	}
	return repo.Name
}

// ByIDs returns the listed tasks, archived ones included, keyed by id. Unknown ids are absent.
func (lc *Lifecycle) ByIDs(ctx context.Context, ids []string) (map[string]domain.Task, error) {
	out := map[string]domain.Task{}
	if len(ids) == 0 {
		return out, nil
	}
	ts, err := lc.d.Tasks.ByIDs(ctx, ids)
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
func (lc *Lifecycle) List(ctx context.Context, f ListFilter) ([]domain.Task, error) {
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 200
	}
	return lc.d.Tasks.List(ctx, f)
}

// Counts returns the number of tasks per status (non-archived); empty when unreadable.
func (lc *Lifecycle) Counts(ctx context.Context) map[domain.TaskStatus]int64 {
	out, err := lc.d.Tasks.CountByStatus(ctx)
	if err != nil {
		lc.d.Log.Warn("counting tasks failed", "err", err)
	}
	return out
}

// Start launches a CREATED task, or queues it when all slots are busy.
func (lc *Lifecycle) Start(ctx context.Context, id, actor string) (domain.Task, error) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	t, err := lc.Get(ctx, id)
	if err != nil {
		return t, err
	}
	if t.Status != domain.StatusCreated {
		return t, fmt.Errorf("%w: only CREATED tasks can be started (task is %s); use resume for finished tasks", ErrInvalidState, t.Status)
	}
	if lc.wtBusy[id] {
		return t, ErrWorktreeBusy
	}
	prov, err := lc.d.Providers.Get(t.Provider)
	if err != nil {
		return t, err
	}
	if ok, why := lc.d.Providers.Detect(prov); !ok {
		return t, fmt.Errorf("provider %s is not available: %s", t.Provider, why)
	}
	active, err := lc.activeCount(ctx)
	if err != nil {
		return t, err
	}
	lc.d.Audit.Record(ctx, actor, "task.start", t.ID, "")
	if active >= int64(lc.opt.MaxConcurrent) {
		err := lc.transitionLocked(ctx, &t, domain.StatusQueued, fmt.Sprintf("waiting for a free slot (max %d concurrent tasks)", lc.opt.MaxConcurrent), TransitionFacts{})
		return t, err
	}
	return t, lc.launchLocked(ctx, &t, "")
}

// launchLocked prepares isolation and context, starts the terminal session and marks
// the task RUNNING. On failure the task is marked FAILED. Callers hold lc.mu.
func (lc *Lifecycle) launchLocked(ctx context.Context, t *domain.Task, resumeID string) error {
	fail := func(err error) error {
		notice := event.Draft{Type: event.AgentFailed, Source: t.Provider, Severity: event.SevWarning, TaskID: t.ID,
			Message: fmt.Sprintf("%s could not start: %s", t.Title, err)}
		// A resumed task cannot move from its final state to FAILED: it keeps its status
		// and the failure is announced alone.
		if terr := lc.transitionLocked(ctx, t, domain.StatusFailed, "launch failed: "+err.Error(), TransitionFacts{}, notice); errors.Is(terr, domain.ErrInvalidState) {
			lc.d.Events.Publish(ctx, notice)
		}
		return err
	}
	prov, err := lc.d.Providers.Get(t.Provider)
	if err != nil {
		return fail(err)
	}
	taskDir := filepath.Join(lc.opt.TasksDir, t.ID)
	if err := os.MkdirAll(taskDir, 0o700); err != nil {
		return fail(err)
	}
	if err := lc.restoreWorktreeLocked(ctx, t); err != nil {
		return fail(err)
	}
	dir := t.WorkingDir
	ws := lc.d.Workspace
	if t.WorktreePath == "" && t.RepoPath != "" && lc.needsWorktree(ctx, *t) {
		start, warning, err := lc.startPoint(ctx, *t)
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
		if err := lc.d.Tasks.SetWorktree(ctx, t.ID, wt, branch, dir); err != nil {
			return fail(err)
		}
		t.WorktreePath, t.Branch, t.WorkingDir = wt, branch, dir
		lc.prepareWorktree(ctx, *t)
		if warning != nil {
			lc.d.Events.Publish(ctx, *warning)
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
		TaskID: t.ID, Prompt: lc.promptFor(*t, resumeID), WorkingDir: dir, Mode: t.Mode, TaskDir: taskDir,
		ResumeSessionID: resumeID, ApprovalTimeout: lc.d.Approvals.Timeout(), Model: t.Model, Effort: t.Effort,
		HookCommand: func(ev string) string {
			return terminal.ShellQuote(lc.opt.HostdPath) + " hook --provider " + t.Provider + " --event " + ev
		},
		StatusLineCommand: lc.statusLineCommand(),
	})
	if err != nil {
		return fail(err)
	}
	for name, body := range launch.Files {
		if err := os.WriteFile(filepath.Join(taskDir, name), body, 0o600); err != nil {
			return fail(err)
		}
	}
	now := lc.d.Now()
	sess := domain.AgentSession{ID: uuid.NewString(), TaskID: t.ID, Provider: t.Provider, ProviderSessionID: launch.ProviderSessionID,
		WorkingDir: dir, State: domain.SessionActive, CreatedAt: now, UpdatedAt: now}
	sess.TmuxSession = lc.opt.SessionPrefix + sess.ID[:8]
	sess.LogPath = filepath.Join(taskDir, sess.ID[:8]+".log")
	env := map[string]string{agent.EnvHookURL: lc.opt.HookURL, agent.EnvHookToken: hookToken, agent.EnvTaskID: t.ID}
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
	if err := lc.d.Sessions.Insert(ctx, sess); err != nil {
		return fail(err)
	}
	if err := lc.d.Runner.Start(sess.TmuxSession, dir, []string{lc.opt.HostdPath, "run-agent", "--spec", specPath}); err != nil {
		os.Remove(specPath)
		lc.d.Sessions.SetState(ctx, sess.ID, domain.SessionEnded, lc.d.Now())
		return fail(err)
	}
	if err := lc.d.Runner.PipeTo(sess.TmuxSession, sess.LogPath); err != nil {
		lc.d.Log.Warn("pipe-pane failed; output log unavailable", "session", sess.TmuxSession, "err", err)
	}
	facts.SessionID = sess.ID
	// Only a resumed id is known to exist. A new session's id is recorded when the agent
	// proves the conversation exists (its first hook, or the headless log at exit): an id
	// assigned at launch is not enough, because Claude can exit at its workspace-trust
	// screen before creating the conversation, and resuming that id then fails.
	facts.ProviderSessionID = resumeID
	facts.HookTokenHash = security.HashSecret(hookToken)
	if t.StartedAt == nil {
		started := lc.d.Now()
		facts.StartedAt = &started
	}
	reason := "agent started"
	if resumeID != "" {
		reason = "agent resumed session " + resumeID
	} else if t.StartedAt != nil {
		reason = "agent restarted in a new session (no earlier conversation to resume)"
	}
	if err := lc.transitionLocked(ctx, t, domain.StatusRunning, reason, TransitionFacts{Launch: facts},
		event.Draft{Type: event.AgentStarted, Source: t.Provider, TaskID: t.ID, SessionID: sess.ID,
			Message: fmt.Sprintf("%s started: %s", displayName(prov), t.Title),
			Payload: map[string]any{"tmux_session": sess.TmuxSession, "mode": t.Mode, "resumed": resumeID != ""}}); err != nil {
		// The task does not know this session (no session id, no hook token): stop the agent
		// instead of leaving it running unmanaged, then record the failure.
		_ = lc.d.Runner.Kill(sess.TmuxSession)
		os.Remove(specPath)
		lc.d.Sessions.SetState(ctx, sess.ID, domain.SessionEnded, lc.d.Now())
		return fail(err)
	}
	return nil
}

func (lc *Lifecycle) promptFor(t domain.Task, resumeID string) string {
	if resumeID != "" {
		return "" // a resumed session continues its own context; the user types next steps
	}
	return workspace.BuildPrompt(t)
}

// needsWorktree decides isolation: always for "worktree", and for "auto" when
// another active task already works in the same repository's main checkout.
func (lc *Lifecycle) needsWorktree(ctx context.Context, t domain.Task) bool {
	switch t.Isolation {
	case "worktree":
		return true
	case "none":
		return false
	}
	n, err := lc.d.Tasks.CountInMainCheckout(ctx, t.RepoPath, t.ID)
	if err != nil {
		lc.d.Log.Warn("counting tasks in the main checkout failed", "task", t.ID, "err", err)
	}
	return n > 0
}

// Cancel stops a task. Active agents get Ctrl+C, then their session is closed.
func (lc *Lifecycle) Cancel(ctx context.Context, id, actor string) (domain.Task, error) {
	return lc.end(ctx, id, actor, domain.StatusCancelled, "cancelled by user", "task.cancel", func(s domain.TaskStatus) error {
		if s.Terminal() {
			return fmt.Errorf("%w: task is already %s", ErrInvalidState, s)
		}
		return nil
	})
}

// Complete records that the user considers the work done: an interactive agent that
// finished its turn is closed and the task becomes COMPLETED. Cancel is for abandoned work.
func (lc *Lifecycle) Complete(ctx context.Context, id, actor string) (domain.Task, error) {
	return lc.end(ctx, id, actor, domain.StatusCompleted, "marked done by user", "task.complete", func(s domain.TaskStatus) error {
		if s != domain.StatusWaitingForInput {
			return fmt.Errorf("%w: only a task waiting for your input can be marked done (task is %s)", ErrInvalidState, s)
		}
		return nil
	})
}

// closeDelay is how long a cancelled agent gets after Ctrl+C before its session closes.
var closeDelay = 3 * time.Second // var: tests shorten it

// end moves a task to a final state chosen by the user and closes its agent session.
func (lc *Lifecycle) end(ctx context.Context, id, actor string, to domain.TaskStatus, reason, action string, allowed func(domain.TaskStatus) error) (domain.Task, error) {
	lc.mu.Lock()
	t, err := lc.Get(ctx, id)
	if err != nil {
		lc.mu.Unlock()
		return t, err
	}
	if err := allowed(t.Status); err != nil {
		lc.mu.Unlock()
		return t, err
	}
	wasActive := t.Status.Active()
	if err := lc.transitionLocked(ctx, &t, to, reason, TransitionFacts{}); err != nil {
		lc.mu.Unlock()
		return t, err
	}
	lc.mu.Unlock()
	lc.d.Audit.Record(ctx, actor, action, t.ID, "")
	lc.d.Approvals.CancelForTask(ctx, t.ID, reason)
	if wasActive {
		if s, err := lc.Session(ctx, t.SessionID); err == nil {
			_ = lc.d.Runner.SendKeys(s.TmuxSession, "C-c")
			bg, delay := context.WithoutCancel(ctx), closeDelay
			go func(s domain.AgentSession) {
				time.Sleep(delay)
				lc.closeSession(s)
				lc.d.Sessions.SetState(bg, s.ID, domain.SessionEnded, lc.d.Now())
			}(s)
		}
	}
	lc.monitor.schedule(ctx)
	return t, nil
}

// Resume continues a finished task's provider session in a new terminal session. When
// the agent never started a conversation (no session id was confirmed), it starts the
// task again in a new session instead.
func (lc *Lifecycle) Resume(ctx context.Context, id, actor string) (domain.Task, error) {
	lc.mu.Lock()
	defer lc.mu.Unlock()
	t, err := lc.Get(ctx, id)
	if err != nil {
		return t, err
	}
	prov, err := lc.d.Providers.Get(t.Provider)
	if err != nil {
		return t, err
	}
	if t.ProviderSessionID != "" && !prov.Capabilities().Resume {
		return t, fmt.Errorf("%w: %s", agent.ErrUnsupported, "resume")
	}
	if !t.Status.Terminal() {
		return t, fmt.Errorf("%w: the agent is still active; open its terminal instead", ErrInvalidState)
	}
	if lc.wtBusy[id] {
		return t, ErrWorktreeBusy
	}
	if ok, why := lc.d.Providers.Detect(prov); !ok {
		return t, fmt.Errorf("provider %s is not available: %s", t.Provider, why)
	}
	active, err := lc.activeCount(ctx)
	if err != nil {
		return t, err
	}
	if active >= int64(lc.opt.MaxConcurrent) {
		return t, fmt.Errorf("all %d task slots are busy; try again when a task finishes", lc.opt.MaxConcurrent)
	}
	if old, err := lc.Session(ctx, t.SessionID); err == nil {
		lc.closeSession(old)
		lc.d.Sessions.SetState(ctx, old.ID, domain.SessionEnded, lc.d.Now())
	}
	lc.d.Audit.Record(ctx, actor, "task.resume", t.ID, nonEmpty(t.ProviderSessionID, "new session"))
	return t, lc.launchLocked(ctx, &t, t.ProviderSessionID)
}

// Sessions lists agent sessions, newest first.
func (lc *Lifecycle) Sessions(ctx context.Context, activeOnly bool) ([]domain.AgentSession, error) {
	return lc.d.Sessions.List(ctx, activeOnly, 200)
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
func (lc *Lifecycle) LiveSession(ctx context.Context, id string) (SessionStatus, error) {
	s, err := lc.Session(ctx, id)
	if err != nil {
		return SessionStatus{}, err
	}
	st, err := lc.d.Runner.State(s.TmuxSession)
	if err != nil {
		return SessionStatus{}, err
	}
	return SessionStatus{AgentSession: s, Exists: st.Exists, Alive: st.Exists && !st.Dead, Attached: st.Attached,
		AttachCommand: lc.d.Runner.AttachCommand(s.TmuxSession)}, nil
}

// Output returns the session's terminal content. When the terminal session is gone it
// returns the final screen saved when the session was closed, or, if none was saved
// (the session vanished on its own), the persisted output log with its terminal
// control sequences removed.
func (lc *Lifecycle) Output(ctx context.Context, sessionID string, lines int, ansi bool) (string, bool, error) {
	s, err := lc.Session(ctx, sessionID)
	if err != nil {
		return "", false, err
	}
	out, err := lc.d.Runner.Capture(s.TmuxSession, lines, ansi)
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
func (lc *Lifecycle) SendInput(ctx context.Context, sessionID, text string, keys []string, actor string) error {
	s, err := lc.Session(ctx, sessionID)
	if err != nil {
		return err
	}
	st, err := lc.d.Runner.State(s.TmuxSession)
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
	if err := lc.d.Runner.SendText(s.TmuxSession, text); err != nil {
		return err
	}
	if text != "" && len(keys) > 0 {
		time.Sleep(textKeysPause)
	}
	if err := lc.d.Runner.SendKeys(s.TmuxSession, keys...); err != nil {
		return err
	}
	lc.d.Audit.Record(ctx, actor, "terminal.input", s.ID, fmt.Sprintf("chars=%d keys=%v", len(text), keys))
	return nil
}

// replyMax caps, in characters, a quick reply typed into a waiting task.
const replyMax = 2000

// Reply types a one-line answer plus Enter into an interactive task that is waiting for
// input. Unlike SendInput it checks the task first: an Inbox item can be stale, and text
// typed into an agent that is working again would land in the middle of its turn. Newlines
// become spaces, because each one would press Enter and submit the answer early.
//
// The task moves to RUNNING ("reply sent") before the text is typed, under the transition
// lock: a second reply, from any device and however close in time, finds it no longer
// waiting (ErrNotWaiting), and the status event closes the question on every phone. If the
// text cannot be typed the task goes back to waiting. The agent's own hook setting RUNNING
// afterwards changes nothing; when it waits again (a new question, Esc in the terminal) a
// reply is accepted. It returns the task as found, so a caller can report the current
// status on ErrNotWaiting.
func (lc *Lifecycle) Reply(ctx context.Context, taskID, text, actor string) (domain.Task, error) {
	lc.mu.Lock()
	t, err := lc.Get(ctx, taskID)
	if err != nil {
		lc.mu.Unlock()
		return t, err
	}
	if t.Mode != agent.ModeInteractive || t.Status != domain.StatusWaitingForInput {
		lc.mu.Unlock()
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
		lc.mu.Unlock()
		return t, fmt.Errorf("a reply must be 1–%d characters (got %d)", replyMax, n)
	}
	found := t
	err = lc.transitionLocked(ctx, &t, domain.StatusRunning, "reply sent", TransitionFacts{})
	lc.mu.Unlock()
	if err != nil {
		return found, err
	}
	// Typing waits for the terminal (and pauses between text and Enter): outside the lock.
	if err := lc.SendInput(ctx, t.SessionID, text, []string{"Enter"}, actor); err != nil {
		lc.setStatusIf(ctx, t.ID, domain.StatusWaitingForInput, "reply not delivered", domain.StatusRunning)
		return found, err
	}
	lc.d.Audit.Record(ctx, actor, "task.reply", t.ID, fmt.Sprintf("chars=%d", n))
	// The question is answered: its inbox entries no longer need attention.
	if err := lc.d.Inbox.MarkWaitingInputRead(ctx, t.ID); err != nil {
		lc.d.Log.Warn("reply sent but its inbox entries were not marked read", "task", t.ID, "err", err)
	}
	return t, nil
}

// Resize changes a session's terminal size.
func (lc *Lifecycle) Resize(ctx context.Context, sessionID string, cols, rows int) error {
	s, err := lc.Session(ctx, sessionID)
	if err != nil {
		return err
	}
	return lc.d.Runner.Resize(s.TmuxSession, cols, rows)
}

// FindByPrefix resolves a full task ID or a unique prefix of at least 8 characters.
func (lc *Lifecycle) FindByPrefix(ctx context.Context, prefix string) (domain.Task, error) {
	prefix = strings.ToLower(strings.TrimSpace(prefix))
	if len(prefix) < 8 {
		return domain.Task{}, errors.New("task id must have at least 8 characters")
	}
	ts, err := lc.d.Tasks.WithIDPrefix(ctx, prefix, 2)
	if err != nil {
		lc.d.Log.Warn("task lookup by prefix failed", "prefix", prefix, "err", err)
		return domain.Task{}, ErrUnavailable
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
func (lc *Lifecycle) ActiveSessionCount() int {
	names, err := lc.d.Runner.List(lc.opt.SessionPrefix)
	if err != nil {
		return 0
	}
	n := 0
	for _, name := range names {
		if st, err := lc.d.Runner.State(name); err == nil && st.Exists && !st.Dead {
			n++
		}
	}
	return n
}

// RunningTaskCount counts tasks occupying an execution slot, for display and keeping the
// Mac awake; 0 when the count cannot be read (activeCount logs it).
func (lc *Lifecycle) RunningTaskCount() int {
	n, _ := lc.activeCount(context.Background())
	return int(n)
}

// MaxConcurrent is the configured slot count.
func (lc *Lifecycle) MaxConcurrent() int { return lc.opt.MaxConcurrent }

// statusLineCommand is hostd's status line command line: it reports the agent's plan limits
// and prints the owner's own status line, when one is configured.
func (lc *Lifecycle) statusLineCommand() string {
	cmd := terminal.ShellQuote(lc.opt.HostdPath) + " statusline"
	if lc.opt.ClaudeStatuslineCommand != "" {
		cmd += " --run " + terminal.ShellQuote(lc.opt.ClaudeStatuslineCommand)
	}
	return cmd
}
