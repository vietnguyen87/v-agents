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
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/check"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

var (
	ErrNotFound         = errors.New("task not found")
	ErrInvalidState     = domain.ErrInvalidState
	ErrHookUnauthorized = errors.New("hook token does not match the task")
	// ErrNotWaiting means a reply arrived for a task that is no longer waiting for input.
	ErrNotWaiting = fmt.Errorf("%w: the task is no longer waiting for your input", ErrInvalidState)
	// ErrUnavailable means the task store could not be read (e.g. the database is locked),
	// so whether the task exists, or how many slots are busy, is unknown. Nothing changed:
	// trying again is safe. The cause is logged, not returned.
	ErrUnavailable = errors.New("task store unavailable; try again")
)

// Options configures the manager.
type Options struct {
	MaxConcurrent int
	TasksDir      string
	SessionPrefix string
	HostdPath     string // executable used as the in-pane launcher and hook forwarder
	// ClaudeStatuslineCommand is the owner's own Claude status line command, run by hostd's
	// status line in hostd's Claude tasks (agents.claude_statusline_command; "" prints none).
	ClaudeStatuslineCommand string
	HookURL                 string // loopback base URL hooks post to
	DefaultProvider         string
	PollInterval            time.Duration
	// DefaultBaseRef is where a new worktree starts when the task names none ("": HEAD);
	// RepoBaseRef overrides it per registered repository name.
	DefaultBaseRef   string
	RepoBaseRef      map[string]string
	RepoGuardedPaths map[string][]string
	RepoChecks       map[string][]check.Rule
	// RepoVerify is the verify command hostd runs on request, per registered repository
	// name; it comes from the configuration only.
	RepoVerify map[string]VerifySettings
	// DefaultIsolation applies when a task does not choose ("": auto); RepoIsolation
	// overrides it per registered repository name.
	DefaultIsolation string
	RepoIsolation    map[string]string
	// AutoArchiveAfter archives finished tasks idle this long (0: off); see Monitor.autoArchive.
	AutoArchiveAfter time.Duration
	// StallAfter alerts once about a running interactive task quiet this long (0: off); see
	// Monitor.watchStall.
	StallAfter time.Duration
}

// Deps are the manager's collaborators, all behind ports.
type Deps struct {
	Tasks     Repository
	Sessions  SessionStore
	Checks    CheckStore
	Tx        domain.TxRunner
	Now       domain.Clock
	Runner    SessionRunner
	Workspace Workspace
	Providers Providers
	Approvals Approvals
	Events    Events
	Audit     Auditor
	Usage     UsageRecorder
	Inbox     Inbox
	Log       *slog.Logger

	// CheckRunner runs repositories' verify commands (POST /tasks/{id}/verify).
	CheckRunner CheckRunner
}

// shared is what the three parts of the manager share: its collaborators and options,
// one lock that serialises state changes and scheduling (always taken before a
// transaction), and what hooks reported about each agent session. The sync.Maps stay in
// memory only.
type shared struct {
	d   Deps
	opt Options

	mu          sync.Mutex
	transcripts sync.Map // task ID -> provider transcript path reported by hooks
	hooked      sync.Map // session ID -> true once any hook arrived from that session
	prompts     sync.Map // session ID -> kind of the startup prompt currently announced
	stalls      sync.Map // session ID -> stallWatch of a session quiet past Options.StallAfter
	startedAt   time.Time

	verify verifyRuns // verify commands hostd is running
}

// Manager is the task module's entry point. Its three parts share one lock:
// Lifecycle runs what the user asks for, HookHandler reacts to provider hooks, and
// Monitor watches agent sessions and starts queued tasks. Manager has Lifecycle's methods
// plus HandleHook, Run, Poll and Recover.
type Manager struct {
	*Lifecycle
	hooks   *HookHandler
	monitor *Monitor
}

func NewManager(d Deps, opt Options) *Manager {
	if opt.PollInterval == 0 {
		opt.PollInterval = 2 * time.Second
	}
	if d.Now == nil {
		d.Now = domain.SystemClock
	}
	sh := &shared{d: d, opt: opt, startedAt: d.Now()}
	sh.verify.ctx, sh.verify.stop = context.WithCancel(context.Background())
	lc := &Lifecycle{shared: sh}
	mon := &Monitor{shared: sh, lc: lc}
	lc.monitor = mon
	return &Manager{Lifecycle: lc, hooks: &HookHandler{shared: sh}, monitor: mon}
}

// HandleHook processes one provider hook event (see HookHandler.HandleHook).
func (m *Manager) HandleHook(ctx context.Context, provider, hookEvent, taskID, token string, body []byte) (agent.HookDecision, error) {
	return m.hooks.HandleHook(ctx, provider, hookEvent, taskID, token, body)
}

// Run polls agent sessions until ctx ends (see Monitor.Run). It then kills the verify
// commands still running and returns once they are stored as interrupted.
func (m *Manager) Run(ctx context.Context) {
	m.monitor.Run(ctx)
	m.stopVerifies()
}

// Poll checks every active task's session once.
func (m *Manager) Poll(ctx context.Context) { m.monitor.Poll(ctx) }

// Recover reconciles stored tasks with the terminal sessions after a daemon restart.
func (m *Manager) Recover(ctx context.Context) RecoveryReport { return m.monitor.Recover(ctx) }

// RecoverVerifies settles the verify runs an earlier hostd left unfinished: it kills what is
// left of each and stores it as interrupted. Call it only once this hostd holds its listening
// port: a second hostd started by mistake must not kill the running one's verify commands.
func (m *Manager) RecoverVerifies(ctx context.Context) { m.recoverVerifies(ctx) }

// Get loads a task. A missing task is ErrNotFound; any other store failure is logged and
// returned as ErrUnavailable, so a locked database is not reported as a deleted task.
func (sh *shared) Get(ctx context.Context, id string) (domain.Task, error) {
	t, err := sh.d.Tasks.Get(ctx, id)
	switch {
	case err == nil:
		return t, nil
	case errors.Is(err, ErrNotFound):
		return t, ErrNotFound
	default:
		sh.d.Log.Warn("task read failed", "task", id, "err", err)
		return t, ErrUnavailable
	}
}

// activeCount counts tasks occupying a slot. When the count cannot be read it is logged
// and ErrUnavailable is returned: callers must not launch on an unknown count, or
// MaxConcurrent could be exceeded.
func (sh *shared) activeCount(ctx context.Context) (int64, error) {
	n, err := sh.d.Tasks.CountActive(ctx)
	if err != nil {
		sh.d.Log.Warn("counting active tasks failed", "err", err)
		return 0, ErrUnavailable
	}
	return n, nil
}

// transitionLocked moves a task to a new state. The stored change, its audit record, its
// task.status_changed event, the notices that announce it (agent completed, waiting for
// input, …) and the Inbox entries projected from those events commit in one transaction:
// when any of them fails nothing is stored or announced, t is left as it was and the error
// is returned, so the phone never misses the news of a state it cannot see, and a retry
// does not repeat an alert. Notices follow the status event, in order. Callers hold sh.mu
// (lock order: sh.mu, then the transaction) and do no terminal or git work inside it.
func (sh *shared) transitionLocked(ctx context.Context, t *domain.Task, to domain.TaskStatus, reason string, f TransitionFacts, notices ...event.Draft) error {
	moves := t.Status != to || f != (TransitionFacts{})
	if !moves && len(notices) == 0 {
		return nil
	}
	var tr domain.Transition
	if moves {
		var err error
		if tr, err = t.TransitionTo(to, reason, sh.d.Now()); err != nil {
			return err
		}
	}
	stored := *t
	err := sh.d.Tx.WithinTx(ctx, func(ctx context.Context) error {
		if moves {
			var err error
			if stored, err = sh.d.Tasks.ApplyTransition(ctx, t.ID, tr, f); err != nil {
				return err
			}
			if tr.From != to {
				sh.d.Audit.Record(ctx, "task-manager", "task.transition", t.ID, fmt.Sprintf("%s -> %s %s", tr.From, to, reason))
				if _, err := sh.d.Events.Publish(ctx, event.Draft{Type: event.TaskStatusChanged, Source: "task-manager", TaskID: t.ID,
					SessionID: stored.SessionID, Message: fmt.Sprintf("%s: %s → %s", stored.Title, tr.From, to),
					Payload: map[string]any{"from": tr.From, "to": to, "reason": reason}}); err != nil {
					return err
				}
			}
		}
		for _, n := range notices {
			if _, err := sh.d.Events.Publish(ctx, n); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		sh.d.Log.Warn("task transition not stored", "task", t.ID, "from", t.Status, "to", to, "err", err)
		return err
	}
	if moves && tr.Finished != nil {
		sh.hooked.Delete(t.SessionID)
		sh.prompts.Delete(t.SessionID)
		sh.stalls.Delete(t.SessionID)
	}
	*t = stored
	return nil
}

// Session loads an agent session record.
func (sh *shared) Session(ctx context.Context, id string) (domain.AgentSession, error) {
	if id == "" {
		return domain.AgentSession{}, errors.New("task has no terminal session")
	}
	s, ok, err := sh.d.Sessions.Get(ctx, id)
	if err != nil || !ok {
		return s, errors.New("session not found")
	}
	return s, nil
}

// closeSession saves the session's final rendered screen (with scrollback and
// colours) and then kills it. The raw output log only holds the drawing commands of
// full-screen agents, so this snapshot is what Output shows once the session is gone.
func (sh *shared) closeSession(s domain.AgentSession) {
	if screen, err := sh.d.Runner.Capture(s.TmuxSession, snapshotLines, true); err == nil && s.LogPath != "" {
		if err := os.WriteFile(screenPath(s), []byte(screen), 0o600); err != nil {
			sh.d.Log.Warn("could not save final terminal screen", "session", s.TmuxSession, "err", err)
		}
	}
	_ = sh.d.Runner.Kill(s.TmuxSession) // the raw output log stays on disk as a fallback
}

// clearStartupPrompt ends an announced startup prompt wait for the session.
func (sh *shared) clearStartupPrompt(ctx context.Context, taskID, sessionID string) {
	if _, ok := sh.prompts.LoadAndDelete(sessionID); ok {
		sh.setStatusIf(ctx, taskID, domain.StatusRunning, "terminal prompt answered", domain.StatusWaitingForApproval)
	}
}

func (sh *shared) collectUsage(ctx context.Context, t domain.Task, s domain.AgentSession) {
	p, err := sh.d.Providers.Get(t.Provider)
	if err != nil {
		return
	}
	src := agent.UsageSource{}
	if t.Mode == agent.ModeHeadless {
		src.LogPath = jsonLogPath(s)
	}
	if tp, ok := sh.transcripts.Load(t.ID); ok {
		src.TranscriptPath = tp.(string)
	}
	u, err := p.Usage(src)
	if err != nil || u == nil {
		return
	}
	if err := sh.d.Usage.Record(ctx, t.ID, t.Provider, s.ID, u); err == nil {
		sh.d.Events.Publish(ctx, event.Draft{Type: event.UsageUpdated, Source: t.Provider, TaskID: t.ID, SessionID: s.ID,
			Message: fmt.Sprintf("%s usage: %d in / %d out tokens", t.Title, u.InputTokens, u.OutputTokens)})
	}
}

// setStatusIf transitions to `to` only when the task is currently in one of `from`.
func (sh *shared) setStatusIf(ctx context.Context, taskID string, to domain.TaskStatus, reason string, from ...domain.TaskStatus) bool {
	return sh.announceIf(ctx, taskID, to, reason, nil, from...)
}

// announceIf is setStatusIf that publishes notice in the transition's transaction: the
// notice exists only if the task moved.
func (sh *shared) announceIf(ctx context.Context, taskID string, to domain.TaskStatus, reason string, notice *event.Draft, from ...domain.TaskStatus) bool {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	t, err := sh.Get(ctx, taskID)
	if err != nil || !slices.Contains(from, t.Status) {
		return false
	}
	var notices []event.Draft
	if notice != nil {
		notices = append(notices, *notice)
	}
	return sh.transitionLocked(ctx, &t, to, reason, TransitionFacts{}, notices...) == nil
}

// announce publishes notice, which stands on its own (an approval request, a startup
// prompt): with the move to `to` when the task is in one of `from`, alone otherwise. It
// reports whether the notice was stored.
func (sh *shared) announce(ctx context.Context, taskID string, to domain.TaskStatus, reason string, notice event.Draft, from ...domain.TaskStatus) bool {
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if t, err := sh.Get(ctx, taskID); err == nil && slices.Contains(from, t.Status) {
		return sh.transitionLocked(ctx, &t, to, reason, TransitionFacts{}, notice) == nil
	}
	_, err := sh.d.Events.Publish(ctx, notice)
	return err == nil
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

func displayName(p agent.Provider) string { return p.Capabilities().DisplayName }

func nonEmpty(s, fallback string) string {
	if strings.TrimSpace(s) == "" {
		return fallback
	}
	return s
}
