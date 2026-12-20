package task

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/check"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

// fakeCheckRunner records what it was asked to run. Each started command ends with the next
// outcome sent on outcomes, or as Stopped when Wait's ctx ends first.
type fakeCheckRunner struct {
	mu       sync.Mutex
	starts   []string // "dir|command|timeout"
	outcomes chan CheckOutcome
	startErr error
	leftover bool           // what KillLeftover reports
	killed   []CheckProcess // KillLeftover calls
}

func newFakeCheckRunner() *fakeCheckRunner {
	return &fakeCheckRunner{outcomes: make(chan CheckOutcome, 10)}
}

var fakeProcess = CheckProcess{PGID: 4242, LeaderStart: 1_700_000_000_000}

func (f *fakeCheckRunner) Start(dir, command string, timeout time.Duration) (RunningCheck, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.startErr != nil {
		return nil, f.startErr
	}
	f.starts = append(f.starts, dir+"|"+command+"|"+timeout.String())
	return fakeRunning{f}, nil
}

func (f *fakeCheckRunner) KillLeftover(p CheckProcess) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.killed = append(f.killed, p)
	return f.leftover
}

func (f *fakeCheckRunner) started() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.starts...)
}

type fakeRunning struct{ f *fakeCheckRunner }

func (fakeRunning) Process() CheckProcess { return fakeProcess }

func (r fakeRunning) Wait(ctx context.Context) CheckOutcome {
	select {
	case o := <-r.f.outcomes:
		return o
	case <-ctx.Done():
		return CheckOutcome{Stopped: true, Output: "half way\n", Duration: time.Second}
	}
}

func exitCode(n int) *int { return &n }

// newVerifyManager has task "v" in status, created with the registered repository my-app,
// whose verify command is "scripts/gate.sh fast" and which marks scripts/gate.sh as lint.
func newVerifyManager(t *testing.T, status domain.TaskStatus) (*Manager, *fakeCheckRunner, string) {
	t.Helper()
	m := newTestManager(t)
	m.d.Workspace = realGit()
	repo, base := repoWithCommit(t)
	r, err := wsOf(m).AddRepository(context.Background(), "my-app", repo)
	if err != nil {
		t.Fatal(err)
	}
	runner := newFakeCheckRunner()
	m.d.CheckRunner = runner
	m.opt.RepoVerify = map[string]VerifySettings{"my-app": {Command: "scripts/gate.sh fast", Timeout: 10 * time.Minute}}
	m.opt.RepoChecks = map[string][]check.Rule{"my-app": {{Command: "scripts/gate.sh", Kind: check.KindLint}}}
	addHookTask(t, m, "v", status)
	worldOf(m).editTask("v", func(tk *domain.Task) { tk.WorkingDir, tk.BaseCommit, tk.RepositoryID = repo, base, r.ID })
	return m, runner, repo
}

// waitRows waits until task "v" has n stored check runs.
func waitRows(t *testing.T, m *Manager, n int) []domain.CheckRun {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if rows := worldOf(m).checkRows("v"); len(rows) >= n {
			return rows
		}
	}
	t.Fatalf("want %d check rows, have %+v", n, worldOf(m).checkRows("v"))
	return nil
}

// waitIdle waits until no verify run of task "v" is in progress.
func waitIdle(t *testing.T, m *Manager) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if !m.verify.isRunning("v") {
			return
		}
	}
	t.Fatal("the verify run did not finish")
}

func checkEvents(t *testing.T, m *Manager) []domain.Event {
	t.Helper()
	all, err := busOf(m).List(context.Background(), event.Query{TaskID: "v"})
	if err != nil {
		t.Fatal(err)
	}
	var out []domain.Event
	for _, e := range all {
		if e.Type == event.CheckRecorded {
			out = append(out, e)
		}
	}
	return out
}

func TestVerifyStoresTheResultHostdObserved(t *testing.T) {
	secret := "sk-" + strings.Repeat("Q", 30)
	for _, tc := range []struct {
		name    string
		outcome CheckOutcome
		result  string
		code    *int
		tail    string // a part the stored tail must hold; "" = no tail
	}{
		{"pass", CheckOutcome{ExitCode: exitCode(0), Output: "ok\n", Duration: 1500 * time.Millisecond}, domain.CheckPass, exitCode(0), ""},
		{"fail", CheckOutcome{ExitCode: exitCode(2), Output: strings.Repeat("x", 3000) + "\nkey " + secret + "\nundefined: foo\n", Duration: time.Second},
			domain.CheckFail, exitCode(2), "undefined: foo"},
		{"timeout", CheckOutcome{TimedOut: true, Output: "still testing\n", Duration: 10 * time.Minute}, domain.CheckInterrupted, nil,
			"still testing\n[hostd: stopped at the 600 s timeout]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, runner, repo := newVerifyManager(t, domain.StatusCompleted)
			runner.outcomes <- tc.outcome
			run, err := m.Verify(context.Background(), "v", "phone")
			if err != nil {
				t.Fatal(err)
			}
			if run.CheckText != "scripts/gate.sh fast" || run.Kind != check.KindLint || run.Timeout != 10*time.Minute {
				t.Fatalf("run = %+v", run)
			}
			rows := waitRows(t, m, 1)
			waitIdle(t, m)
			got := rows[0]
			if got.Source != domain.CheckSourceHostd || got.Result != tc.result || got.ID != run.ID || got.Ref != "hostd:"+run.ID ||
				got.SessionID != "" || got.Kind != check.KindLint || got.CheckText != "scripts/gate.sh fast" ||
				got.DurationMs != tc.outcome.Duration.Milliseconds() {
				t.Fatalf("row = %+v", got)
			}
			if (got.ExitCode == nil) != (tc.code == nil) || (got.ExitCode != nil && *got.ExitCode != *tc.code) {
				t.Fatalf("exit code %v, want %v", got.ExitCode, tc.code)
			}
			if tc.tail == "" && got.OutputTail != "" || !strings.Contains(got.OutputTail, tc.tail) ||
				strings.Contains(got.OutputTail, secret) || len([]rune(got.OutputTail)) > maxCheckTail {
				t.Fatalf("tail %q", got.OutputTail)
			}
			head := gitT(t, repo, "rev-parse", "HEAD")
			if got.RecordedHead != head || got.Fingerprint == "" {
				t.Fatalf("head %q fingerprint %q, want the work tree's at the start (%s)", got.RecordedHead, got.Fingerprint, head)
			}
			if s := runner.started(); len(s) != 1 || s[0] != repo+"|scripts/gate.sh fast|10m0s" {
				t.Fatalf("started %v", s)
			}
			if a := worldOf(m).auditsOf("task.verify"); len(a) != 1 || a[0].Actor != "phone" || a[0].Target != "v" ||
				!strings.Contains(a[0].Detail, "run="+run.ID) {
				t.Fatalf("audit %+v", a)
			}
			evs := checkEvents(t, m)
			var p map[string]any
			if len(evs) != 1 || json.Unmarshal([]byte(evs[0].Payload), &p) != nil || p["source"] != "hostd" || p["result"] != tc.result {
				t.Fatalf("events %+v", evs)
			}
			if _, err := os.Stat(filepath.Join(m.opt.TasksDir, "v", verifyMarkerFile)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("marker left behind: %v", err)
			}
		})
	}
}

func TestVerifyRunsOnlyWhenNoAgentTurnRuns(t *testing.T) {
	for _, s := range []domain.TaskStatus{domain.StatusCreated, domain.StatusQueued, domain.StatusRunning, domain.StatusWaitingForApproval} {
		m, runner, _ := newVerifyManager(t, s)
		_, err := m.Verify(context.Background(), "v", "phone")
		if !errors.Is(err, ErrInvalidState) || !strings.Contains(err.Error(), "no agent turn is running") {
			t.Errorf("%s: %v", s, err)
		}
		if len(runner.started()) != 0 || len(worldOf(m).auditsOf("task.verify")) != 0 {
			t.Errorf("%s: started or audited a refused run", s)
		}
	}
	for _, s := range []domain.TaskStatus{domain.StatusWaitingForInput, domain.StatusCompleted, domain.StatusFailed, domain.StatusCancelled} {
		m, runner, _ := newVerifyManager(t, s)
		runner.outcomes <- CheckOutcome{ExitCode: exitCode(0)}
		if _, err := m.Verify(context.Background(), "v", "phone"); err != nil {
			t.Errorf("%s: %v", s, err)
		}
		waitRows(t, m, 1)
	}
}

func TestVerifyRefusesWithoutACommandOrWorkTree(t *testing.T) {
	ctx := context.Background()
	m, runner, repo := newVerifyManager(t, domain.StatusCompleted)
	if _, err := m.Verify(ctx, "missing", "phone"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown task: %v", err)
	}

	m.opt.RepoVerify = nil
	if _, err := m.Verify(ctx, "v", "phone"); !errors.Is(err, ErrInvalidState) || !strings.Contains(err.Error(), "repository my-app has no verify command") {
		t.Fatalf("no config: %v", err)
	}
	m.opt.RepoVerify = map[string]VerifySettings{"other": {Command: "true", Timeout: time.Minute}}
	if _, err := m.Verify(ctx, "v", "phone"); !errors.Is(err, ErrInvalidState) {
		t.Fatalf("config for another repository: %v", err)
	}
	m.opt.RepoVerify = map[string]VerifySettings{"my-app": {Command: "scripts/gate.sh fast", Timeout: time.Minute}}

	worldOf(m).editTask("v", func(tk *domain.Task) { tk.RepositoryID = "" })
	if _, err := m.Verify(ctx, "v", "phone"); !errors.Is(err, ErrInvalidState) || !strings.Contains(err.Error(), "registered repository") {
		t.Fatalf("task without a registered repository: %v", err)
	}
	repoID := ""
	if r, err := wsOf(m).FindRepository(ctx, "my-app"); err == nil {
		repoID = r.ID
	}
	worldOf(m).editTask("v", func(tk *domain.Task) { tk.RepositoryID = repoID })

	removed := time.Now()
	worldOf(m).editTask("v", func(tk *domain.Task) { tk.WorktreePath, tk.WorktreeRemovedAt = repo, &removed })
	if _, err := m.Verify(ctx, "v", "phone"); !errors.Is(err, ErrInvalidState) || !strings.Contains(err.Error(), "worktree was removed") {
		t.Fatalf("removed worktree: %v", err)
	}
	worldOf(m).editTask("v", func(tk *domain.Task) {
		tk.WorktreePath, tk.WorktreeRemovedAt, tk.WorkingDir = "", nil, filepath.Join(repo, "gone")
	})
	if _, err := m.Verify(ctx, "v", "phone"); !errors.Is(err, ErrInvalidState) || !strings.Contains(err.Error(), "no live work tree") {
		t.Fatalf("missing work tree: %v", err)
	}
	worldOf(m).editTask("v", func(tk *domain.Task) { tk.WorkingDir = repo })

	runner.startErr = errors.New("no shell")
	if _, err := m.Verify(ctx, "v", "phone"); !errors.Is(err, ErrVerifyNotStarted) || errors.Is(err, ErrInvalidState) {
		t.Fatalf("start failure: %v", err)
	}
	runner.startErr = nil
	if len(runner.started()) != 0 || len(worldOf(m).auditsOf("task.verify")) != 0 {
		t.Fatal("a refused run was started or audited")
	}
	// Every refusal released its claim: a run can start now.
	runner.outcomes <- CheckOutcome{ExitCode: exitCode(0)}
	if _, err := m.Verify(ctx, "v", "phone"); err != nil {
		t.Fatal(err)
	}
	waitRows(t, m, 1)
}

func TestVerifyAllowsOneRunPerTask(t *testing.T) {
	ctx := context.Background()
	m, runner, _ := newVerifyManager(t, domain.StatusWaitingForInput)
	if _, err := m.Verify(ctx, "v", "phone"); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Verify(ctx, "v", "laptop"); !errors.Is(err, ErrVerifyRunning) {
		t.Fatalf("second request: %v", err)
	}
	l, err := m.Checks(ctx, "v")
	if err != nil || l.Verify == nil || !l.Verify.Running || l.Verify.CheckText != "scripts/gate.sh fast" {
		t.Fatalf("check list while running: %+v %v", l.Verify, err)
	}
	// The command's folder is not removed under it.
	worldOf(m).editTask("v", func(tk *domain.Task) { tk.WorktreePath, tk.Status = tk.WorkingDir, domain.StatusCompleted })
	if _, err := m.RemoveWorktree(ctx, "v", "phone", ""); !errors.Is(err, ErrVerifyRunning) {
		t.Fatalf("worktree removal during a run: %v", err)
	}
	if _, err := m.Archive(ctx, "v", "phone", ArchiveOptions{RemoveWorktree: true}); !errors.Is(err, ErrVerifyRunning) {
		t.Fatalf("archive with removal during a run: %v", err)
	}
	if worldOf(m).task("v").Archived {
		t.Fatal("archived while the worktree could not be settled")
	}
	runner.outcomes <- CheckOutcome{ExitCode: exitCode(1), Output: "boom"}
	waitRows(t, m, 1)
	waitIdle(t, m)
	runner.outcomes <- CheckOutcome{ExitCode: exitCode(0)}
	if _, err := m.Verify(ctx, "v", "phone"); err != nil {
		t.Fatalf("after the first run ended: %v", err)
	}
	waitRows(t, m, 2)
	if n := len(runner.started()); n != 2 {
		t.Fatalf("started %d commands, want 2", n)
	}
}

// A hostd run and an agent run of the same command are separate entries of the check list.
func TestCheckListKeepsHostdAndAgentRunsApart(t *testing.T) {
	ctx := context.Background()
	m, runner, _ := newVerifyManager(t, domain.StatusCompleted)
	now := time.Now().UTC()
	if _, err := m.d.Checks.InsertNew(ctx, domain.CheckRun{ID: "a1", TaskID: "v", Source: domain.CheckSourceAgent, Provider: "claude",
		Ref: "tool-1", Kind: check.KindLint, CheckText: "scripts/gate.sh fast", Result: domain.CheckPass, ExitCode: exitCode(0),
		ObservedAt: now, CreatedAt: now}); err != nil {
		t.Fatal(err)
	}
	runner.outcomes <- CheckOutcome{ExitCode: exitCode(1), Output: "FAIL"}
	if _, err := m.Verify(ctx, "v", "phone"); err != nil {
		t.Fatal(err)
	}
	waitRows(t, m, 2)
	waitIdle(t, m)
	l, err := m.Checks(ctx, "v")
	if err != nil {
		t.Fatal(err)
	}
	if len(l.Checks) != 2 || l.Checks[0].Source != domain.CheckSourceHostd || l.Checks[0].Result != domain.CheckFail ||
		l.Checks[1].Source != domain.CheckSourceAgent || l.Checks[1].Result != domain.CheckPass {
		t.Fatalf("checks %+v", l.Checks)
	}
	if l.Checks[0].Stale == nil || *l.Checks[0].Stale {
		t.Fatalf("hostd run on an unchanged work tree: stale %v", l.Checks[0].Stale)
	}
	if l.Verify == nil || l.Verify.Running {
		t.Fatalf("verify status %+v", l.Verify)
	}
	m.opt.RepoVerify = nil
	if l, _ := m.Checks(ctx, "v"); l.Verify != nil {
		t.Fatalf("verify status without a command: %+v", l.Verify)
	}
}

// hostd stopping kills a run in progress and stores it as interrupted before Run returns.
func TestVerifyStoppedWithHostdIsInterrupted(t *testing.T) {
	m, _, _ := newVerifyManager(t, domain.StatusCompleted)
	if _, err := m.Verify(context.Background(), "v", "phone"); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Run did not return")
	}
	rows := worldOf(m).checkRows("v") // stored before Run returned
	if len(rows) != 1 || rows[0].Result != domain.CheckInterrupted || rows[0].ExitCode != nil ||
		rows[0].OutputTail != "half way\n[hostd: stopped because hostd stopped]" {
		t.Fatalf("rows %+v", rows)
	}
	if _, err := os.Stat(filepath.Join(m.opt.TasksDir, "v", verifyMarkerFile)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("marker left behind: %v", err)
	}
	if _, err := m.Verify(context.Background(), "v", "phone"); !errors.Is(err, ErrInvalidState) || !strings.Contains(err.Error(), "stopping") {
		t.Fatalf("verify after stop: %v", err)
	}
}

// A run a hostd left behind when it did not stop cleanly is killed and stored as interrupted
// when hostd starts again.
func TestVerifyLeftByAStoppedHostdIsSettledAtStart(t *testing.T) {
	for _, leftover := range []bool{true, false} {
		old, runner, _ := newVerifyManager(t, domain.StatusCompleted)
		if _, err := old.Verify(context.Background(), "v", "phone"); err != nil {
			t.Fatal(err)
		}
		marker := filepath.Join(old.opt.TasksDir, "v", verifyMarkerFile)
		if _, err := os.Stat(marker); err != nil {
			t.Fatalf("no marker while the run is in progress: %v", err)
		}
		// The old hostd is gone without storing anything; a new one starts on the same data.
		runner.leftover = leftover
		next := NewManager(old.d, old.opt)
		next.RecoverVerifies(context.Background())

		rows := worldOf(next).checkRows("v")
		want := "nothing of it was still running"
		if leftover {
			want = "what was left of it was killed"
		}
		if len(rows) != 1 || rows[0].Result != domain.CheckInterrupted || rows[0].Source != domain.CheckSourceHostd ||
			rows[0].ExitCode != nil || !strings.Contains(rows[0].OutputTail, want) || rows[0].Fingerprint == "" {
			t.Fatalf("leftover %v: rows %+v", leftover, rows)
		}
		if len(runner.killed) != 1 || runner.killed[0] != fakeProcess {
			t.Fatalf("KillLeftover calls %+v", runner.killed)
		}
		if a := worldOf(next).auditsOf("task.verify_interrupted"); len(a) != 1 || !strings.Contains(a[0].Detail, "killed="+map[bool]string{true: "true", false: "false"}[leftover]) {
			t.Fatalf("audit %+v", a)
		}
		if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("marker left behind: %v", err)
		}
		old.stopVerifies() // end the old run's goroutine; its row is already stored
		if rows := worldOf(next).checkRows("v"); len(rows) != 1 {
			t.Fatalf("the run was stored twice: %+v", rows)
		}
	}
}

func TestUnreadableVerifyMarkerIsRemoved(t *testing.T) {
	m, runner, _ := newVerifyManager(t, domain.StatusCompleted)
	for name, body := range map[string]string{"v": "{not json", "other": `{"run_id":"r","task_id":"v"}`} {
		dir := filepath.Join(m.opt.TasksDir, name)
		os.MkdirAll(dir, 0o700)
		if err := os.WriteFile(filepath.Join(dir, verifyMarkerFile), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m.RecoverVerifies(context.Background())
	if left, _ := filepath.Glob(filepath.Join(m.opt.TasksDir, "*", verifyMarkerFile)); len(left) != 0 {
		t.Fatalf("markers left: %v", left)
	}
	if len(runner.killed) != 0 || len(worldOf(m).checkRows("v")) != 0 {
		t.Fatal("acted on an unreadable or misplaced marker")
	}
}

// An agent-reported run is stored and announced with source agent.
func TestAgentCheckRunsCarryTheirSource(t *testing.T) {
	m, bus, _, _ := newCheckManager(t, "claude")
	hook(t, m, "claude", "PostToolUse", bash("t1", "go test ./..."))
	rows := checkRows(t, m)
	if len(rows) != 1 || rows[0].Source != domain.CheckSourceAgent {
		t.Fatalf("rows %+v", rows)
	}
	all, err := bus.List(context.Background(), event.Query{TaskID: "c"})
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if e.Type == event.CheckRecorded {
			var p map[string]any
			if json.Unmarshal([]byte(e.Payload), &p) != nil || p["source"] != "agent" {
				t.Fatalf("payload %s", e.Payload)
			}
			return
		}
	}
	t.Fatal("no check.recorded event")
}
