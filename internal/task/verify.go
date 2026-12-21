package task

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/vietnguyen87/v-agents/internal/check"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/security"
)

// A verify run is the repository's configured verify command, which hostd runs itself in a
// task's work tree through the CheckRunner port: not in the agent's terminal session and not
// through the hook endpoint, so its result does not depend on what the agent reports. It is
// stored in check_runs with source hostd.

// VerifySettings is one repository's verify command, from the configuration only.
type VerifySettings struct {
	Command string
	Timeout time.Duration
}

// VerifyRun is a verify run that started.
type VerifyRun struct {
	ID        string
	TaskID    string
	Kind      string
	CheckText string
	Timeout   time.Duration
	StartedAt time.Time
}

// VerifyStatus is the task's verify command as the check list shows it.
type VerifyStatus struct {
	CheckText string
	Running   bool
}

// ErrVerifyRunning refuses a second verify run of the same task, and the removal of its
// worktree while a run is in progress.
var ErrVerifyRunning = fmt.Errorf("%w: a verify run is in progress for this task; try again when it ends", ErrInvalidState)

// ErrVerifyNotStarted is a verify command the system could not start (no shell, no process
// left, the folder vanished): not the request's fault.
var ErrVerifyNotStarted = errors.New("the verify command could not start")

const (
	// verifyMarkerFile sits in the task's folder while its verify command runs, so a hostd
	// that did not stop cleanly can kill what is left and store the run as interrupted.
	verifyMarkerFile = "verify.json"
	maxVerifyMarker  = 64 << 10
	maxVerifyText    = 200 // characters of the command kept as the check text
)

// verifyRuns are the verify commands this hostd runs, at most one per task. ctx ends when
// hostd stops, which kills them; wg counts the runs not yet stored. mu is its own lock, so
// reading whether a run is in progress never waits for shared.mu (held during launches).
type verifyRuns struct {
	ctx     context.Context
	stop    context.CancelFunc
	wg      sync.WaitGroup
	mu      sync.Mutex
	running map[string]bool // task ID -> a run is in progress
}

// isRunning reports whether a run of the task is in progress.
func (v *verifyRuns) isRunning(taskID string) bool {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.running[taskID]
}

// verifyMarker is what a verify run needs to be stored once it ends, by this hostd or the next.
type verifyMarker struct {
	RunID          string       `json:"run_id"`
	TaskID         string       `json:"task_id"`
	Kind           string       `json:"kind"`
	CheckText      string       `json:"check"`
	Head           string       `json:"head"`
	Fingerprint    string       `json:"fingerprint"`
	TimeoutSeconds int64        `json:"timeout_seconds"`
	StartedAt      time.Time    `json:"started_at"`
	Process        CheckProcess `json:"process"`
}

// row is the check run m becomes, finished at now; the caller sets the result.
func (m verifyMarker) row(now time.Time) domain.CheckRun {
	return domain.CheckRun{ID: m.RunID, TaskID: m.TaskID, Source: domain.CheckSourceHostd, Provider: domain.CheckSourceHostd,
		Ref: "hostd:" + m.RunID, Kind: m.Kind, CheckText: m.CheckText, RecordedHead: m.Head, Fingerprint: m.Fingerprint,
		ObservedAt: now, CreatedAt: now}
}

// Verify starts the task's repository's verify command in the task's work tree and returns
// once it runs; the result is stored when it ends. It is refused (ErrInvalidState) while an
// agent turn may be running, without a configured command, without a live work tree, and
// while a run of the same task is in progress. The command comes from the configuration only.
func (lc *Lifecycle) Verify(ctx context.Context, id, actor string) (VerifyRun, error) {
	lc.mu.Lock()
	t, v, name, err := lc.claimVerifyLocked(ctx, id)
	lc.mu.Unlock()
	if err != nil {
		return VerifyRun{}, err
	}
	run, err := lc.startVerify(ctx, t, v, name, actor)
	if err != nil {
		lc.releaseVerify(id)
	}
	return run, err
}

// claimVerifyLocked checks that a verify run may start and marks the task's run in progress.
// Callers hold lc.mu.
func (lc *Lifecycle) claimVerifyLocked(ctx context.Context, id string) (domain.Task, VerifySettings, string, error) {
	t, err := lc.Get(ctx, id)
	if err != nil {
		return t, VerifySettings{}, "", err
	}
	v, name, err := lc.verifyAllowed(ctx, t)
	switch {
	case err != nil:
		return t, v, name, err
	case lc.wtBusy[id]:
		return t, v, name, ErrWorktreeBusy
	}
	// Checked and set under verify.mu, which stopVerifies holds to cancel: no run is added
	// once hostd waits for the runs to end.
	lc.verify.mu.Lock()
	defer lc.verify.mu.Unlock()
	switch {
	case lc.verify.running[id]:
		return t, v, name, ErrVerifyRunning
	case lc.verify.ctx.Err() != nil:
		return t, v, name, fmt.Errorf("%w: hostd is stopping", ErrInvalidState)
	}
	if lc.verify.running == nil {
		lc.verify.running = map[string]bool{}
	}
	lc.verify.running[id] = true
	lc.verify.wg.Add(1)
	return t, v, name, nil
}

// verifyAllowed applies the rules of Verify that depend on the task alone: its status, its
// repository's verify command and a worktree hostd has not removed.
func (sh *shared) verifyAllowed(ctx context.Context, t domain.Task) (VerifySettings, string, error) {
	if t.Status != domain.StatusWaitingForInput && !t.Status.Terminal() {
		return VerifySettings{}, "", fmt.Errorf("%w: verify runs only while no agent turn is running "+
			"(WAITING_FOR_INPUT, COMPLETED, FAILED or CANCELLED); the task is %s", ErrInvalidState, t.Status)
	}
	v, name, err := sh.verifyFor(ctx, t)
	if err == nil && t.WorktreePath != "" && t.WorktreeRemovedAt != nil {
		err = fmt.Errorf("%w: the task's worktree was removed; resume the task to recreate it", ErrInvalidState)
	}
	return v, name, err
}

// VerifyAction is what the task sheet offers for a verify run of t: VerifyRunning while one is
// in progress, VerifyReady when Verify would start one, else VerifyHidden. It applies Verify's
// rules except one: a worktree being changed by an archive, removal or launch is not seen
// here, because reading that waits for the launch lock; Verify refuses it with a 409.
func (lc *Lifecycle) VerifyAction(ctx context.Context, t domain.Task) VerifyAction {
	if lc.verify.isRunning(t.ID) {
		return VerifyRunning
	}
	if lc.verify.ctx.Err() != nil {
		return VerifyHidden // hostd is stopping
	}
	if _, _, err := lc.verifyAllowed(ctx, t); err != nil {
		return VerifyHidden
	}
	if _, err := diffTarget(lc.d.Workspace, t); err != nil {
		return VerifyHidden // no live work tree: startVerify would refuse
	}
	return VerifyReady
}

// verifyFor returns the verify command of the task's registered repository and its name.
func (sh *shared) verifyFor(ctx context.Context, t domain.Task) (VerifySettings, string, error) {
	if t.RepositoryID == "" {
		return VerifySettings{}, "", fmt.Errorf("%w: the task was not created with a registered repository, so it has no verify command", ErrInvalidState)
	}
	name := sh.repoNameOf(ctx, t)
	if name == "" {
		return VerifySettings{}, "", fmt.Errorf("%w: the task's repository is no longer registered", ErrInvalidState)
	}
	v, ok := sh.opt.RepoVerify[name]
	if !ok || sh.d.CheckRunner == nil {
		return VerifySettings{}, name, fmt.Errorf("%w: repository %s has no verify command (workspace.repositories.%s.verify in the configuration)",
			ErrInvalidState, name, name)
	}
	return v, name, nil
}

// startVerify takes the work tree's head and fingerprint, starts the command and leaves a
// goroutine to store its result. On error the caller releases the claim.
func (lc *Lifecycle) startVerify(ctx context.Context, t domain.Task, v VerifySettings, repoName, actor string) (VerifyRun, error) {
	tg, err := diffTarget(lc.d.Workspace, t)
	if err != nil {
		return VerifyRun{}, fmt.Errorf("%w: the task has no live work tree (%s)", ErrInvalidState, strings.TrimPrefix(err.Error(), ErrInvalidState.Error()+": "))
	}
	m := verifyMarker{RunID: uuid.NewString(), TaskID: t.ID, Kind: verifyKind(v.Command, lc.opt.RepoChecks[repoName]),
		CheckText: verifyCheckText(v.Command), TimeoutSeconds: int64(v.Timeout / time.Second)}
	m.Head, m.Fingerprint = fingerprintNow(lc.d.Workspace, tg.dir)
	m.StartedAt = lc.d.Now()
	p, err := lc.d.CheckRunner.Start(tg.dir, v.Command, v.Timeout)
	if err != nil {
		lc.d.Log.Warn("verify command did not start", "task", t.ID, "err", err)
		return VerifyRun{}, fmt.Errorf("%w: %w", ErrVerifyNotStarted, err)
	}
	m.Process = p.Process()
	lc.writeVerifyMarker(m)
	lc.d.Audit.Record(ctx, actor, "task.verify", t.ID, fmt.Sprintf("run=%s check=%s timeout=%ds", m.RunID, m.CheckText, m.TimeoutSeconds))
	go lc.finishVerify(t.Title, p, m)
	return VerifyRun{ID: m.RunID, TaskID: t.ID, Kind: m.Kind, CheckText: m.CheckText, Timeout: v.Timeout, StartedAt: m.StartedAt}, nil
}

// finishVerify waits for the command and stores its result; a timeout or hostd stopping is
// interrupted, with no exit code.
func (sh *shared) finishVerify(title string, p RunningCheck, m verifyMarker) {
	defer sh.releaseVerify(m.TaskID)
	o := p.Wait(sh.verify.ctx)
	row := m.row(sh.d.Now())
	row.DurationMs = o.Duration.Milliseconds()
	note := ""
	switch {
	case o.TimedOut:
		row.Result, note = domain.CheckInterrupted, fmt.Sprintf("[hostd: stopped at the %d s timeout]", m.TimeoutSeconds)
	case o.Stopped:
		row.Result, note = domain.CheckInterrupted, "[hostd: stopped because hostd stopped]"
	case o.ExitCode == nil:
		row.Result, note = domain.CheckInterrupted, "[hostd: the command's exit status could not be read]"
	default:
		code := *o.ExitCode
		row.ExitCode, row.Result = &code, domain.CheckPass
		if code != 0 {
			row.Result = domain.CheckFail
		}
	}
	if row.Result != domain.CheckPass {
		row.OutputTail = verifyTail(o.Output, note)
	}
	sh.storeVerify(context.Background(), title, row)
}

func (sh *shared) releaseVerify(taskID string) {
	sh.verify.mu.Lock()
	delete(sh.verify.running, taskID)
	sh.verify.mu.Unlock()
	sh.verify.wg.Done()
}

// storeVerify stores a finished verify run and then removes its marker. When the row cannot
// be stored the marker stays, and the next start stores the run as interrupted.
func (sh *shared) storeVerify(ctx context.Context, title string, row domain.CheckRun) {
	if _, err := sh.storeCheck(ctx, title, "task-manager", row); err != nil {
		sh.d.Log.Warn("verify result not stored", "task", row.TaskID, "err", err)
		return
	}
	if err := os.Remove(sh.verifyMarkerPath(row.TaskID)); err != nil && !errors.Is(err, os.ErrNotExist) {
		sh.d.Log.Warn("verify marker not removed", "task", row.TaskID, "err", err)
	}
}

// stopVerifies kills the running verify commands (hostd is stopping) and returns once each
// is stored as interrupted. Later Verify calls are refused.
func (sh *shared) stopVerifies() {
	sh.verify.mu.Lock()
	sh.verify.stop()
	sh.verify.mu.Unlock()
	sh.verify.wg.Wait()
}

// recoverVerifies settles the runs an earlier hostd left: it kills what is left of each
// command's process group (when its leader is still the process that was started) and stores
// the run as interrupted.
func (sh *shared) recoverVerifies(ctx context.Context) {
	if sh.opt.TasksDir == "" {
		return
	}
	paths, _ := filepath.Glob(filepath.Join(sh.opt.TasksDir, "*", verifyMarkerFile))
	for _, path := range paths {
		m, err := readVerifyMarker(path)
		if err != nil {
			sh.d.Log.Warn("unreadable verify marker removed", "path", path, "err", err)
			os.Remove(path)
			continue
		}
		killed := sh.d.CheckRunner != nil && sh.d.CheckRunner.KillLeftover(m.Process)
		sh.d.Audit.Record(ctx, "hostd", "task.verify_interrupted", m.TaskID, fmt.Sprintf("run=%s killed=%t", m.RunID, killed))
		row := m.row(sh.d.Now())
		row.Result = domain.CheckInterrupted
		row.OutputTail = "[hostd: hostd stopped during the run; nothing of it was still running at the next start]"
		if killed {
			row.OutputTail = "[hostd: hostd stopped during the run; what was left of it was killed at the next start]"
		}
		title := m.TaskID
		if t, err := sh.d.Tasks.Get(ctx, m.TaskID); err == nil {
			title = t.Title
		}
		sh.storeVerify(ctx, title, row)
	}
}

func (sh *shared) verifyMarkerPath(taskID string) string {
	return filepath.Join(sh.opt.TasksDir, taskID, verifyMarkerFile)
}

// writeVerifyMarker records a started run; a failure only costs the restart recovery.
func (sh *shared) writeVerifyMarker(m verifyMarker) {
	if sh.opt.TasksDir == "" {
		return
	}
	raw, _ := json.Marshal(m)
	path := sh.verifyMarkerPath(m.TaskID)
	err := os.MkdirAll(filepath.Dir(path), 0o700)
	if err == nil {
		err = os.WriteFile(path, raw, 0o600)
	}
	if err != nil {
		sh.d.Log.Warn("verify marker not written; a hostd crash would leave the run unrecorded", "task", m.TaskID, "err", err)
	}
}

// readVerifyMarker reads a marker, which must belong to the task folder it is in.
func readVerifyMarker(path string) (verifyMarker, error) {
	var m verifyMarker
	f, err := os.Open(path)
	if err != nil {
		return m, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxVerifyMarker+1))
	switch {
	case err != nil:
		return m, err
	case len(raw) > maxVerifyMarker:
		return m, errors.New("too large")
	}
	if err := json.Unmarshal(raw, &m); err != nil {
		return m, err
	}
	if m.RunID == "" || m.TaskID != filepath.Base(filepath.Dir(path)) {
		return m, errors.New("does not match its task")
	}
	return m, nil
}

// verifyStatus is the task's verify command, nil when it has none.
func (lc *Lifecycle) verifyStatus(ctx context.Context, t domain.Task) *VerifyStatus {
	v, _, err := lc.verifyFor(ctx, t)
	if err != nil {
		return nil
	}
	return &VerifyStatus{CheckText: verifyCheckText(v.Command), Running: lc.verify.isRunning(t.ID)}
}

// verifyKind is the command's kind as the classifier reads it (with the repository's check
// rules), else test.
func verifyKind(command string, rules []check.Rule) string {
	if mt, ok := check.ClassifyWithRules(command, rules); ok {
		return mt.Kind
	}
	return check.KindTest
}

// verifyCheckText is the configured command as stored and shown: redacted, at most
// maxVerifyText characters.
func verifyCheckText(command string) string {
	if r := []rune(security.Redact(command)); len(r) > maxVerifyText {
		return string(r[:maxVerifyText])
	}
	return security.Redact(command)
}

// verifyTail is the end of the command's output, redacted, with hostd's note on why the run
// was interrupted as its last line.
func verifyTail(output, note string) string {
	tail := security.Redact(output)
	if note != "" {
		if tail = strings.TrimRight(tail, "\n"); tail != "" {
			tail += "\n"
		}
		tail += note
	}
	return lastRunes(tail, maxCheckTail)
}
