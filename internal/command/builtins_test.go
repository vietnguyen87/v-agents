package command

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/gitexec"
	"github.com/vietnguyen87/v-agents/internal/resource"
	"github.com/vietnguyen87/v-agents/internal/security"
	"github.com/vietnguyen87/v-agents/internal/task"
	"github.com/vietnguyen87/v-agents/internal/usage"
	"github.com/vietnguyen87/v-agents/internal/workspace"
)

type fakeTasks struct {
	tasks             []domain.Task
	started, canceled []string
	listed            task.ListFilter
}

func (f *fakeTasks) List(_ context.Context, lf task.ListFilter) ([]domain.Task, error) {
	f.listed = lf
	return f.tasks, nil
}

func (f *fakeTasks) FindByPrefix(_ context.Context, prefix string) (domain.Task, error) {
	for _, t := range f.tasks {
		if strings.HasPrefix(t.ID, prefix) {
			return t, nil
		}
	}
	return domain.Task{}, errors.New("no task matches " + prefix)
}

func (f *fakeTasks) Start(ctx context.Context, id, actor string) (domain.Task, error) {
	f.started = append(f.started, id+" by "+actor)
	t, _ := f.FindByPrefix(ctx, id)
	t.Status = domain.StatusRunning
	return t, nil
}

func (f *fakeTasks) Cancel(ctx context.Context, id, actor string) (domain.Task, error) {
	f.canceled = append(f.canceled, id+" by "+actor)
	t, _ := f.FindByPrefix(ctx, id)
	t.Status = domain.StatusCancelled
	return t, nil
}

func (f *fakeTasks) LiveSession(_ context.Context, id string) (task.SessionStatus, error) {
	return task.SessionStatus{AttachCommand: "tmux attach -t " + id}, nil
}

type fakeUsage struct{ totals []usage.ProviderTotal }

func (f fakeUsage) Summary(context.Context, time.Time) ([]usage.ProviderTotal, error) {
	return f.totals, nil
}

type fakeHost struct{ s resource.Snapshot }

func (f fakeHost) Last() resource.Snapshot { return f.s }

type fakeRepos struct {
	repos   []domain.Repository
	guard   *security.PathGuard
	gitFail map[string]error // git subcommand -> error to return instead of running it
}

// realGit answers the git questions of fakeRepos with the real git adapter.
var realGit = workspace.NewManager(nil, security.NewPathGuard(nil), gitexec.New(), "")

func (fakeRepos) IsGitRepo(dir string) bool       { return realGit.IsGitRepo(dir) }
func (fakeRepos) CurrentBranch(dir string) string { return realGit.CurrentBranch(dir) }
func (f fakeRepos) Git(dir string, args ...string) (string, error) {
	if err := f.gitFail[args[0]]; err != nil {
		return "", err
	}
	return realGit.Git(dir, args...)
}

func (f fakeRepos) FindRepository(_ context.Context, name string) (domain.Repository, error) {
	for _, r := range f.repos {
		if r.Name == name || r.ID == name {
			return r, nil
		}
	}
	return domain.Repository{}, errors.New("repository " + name + " is not registered")
}

func (f fakeRepos) ListRepositories(context.Context) ([]domain.Repository, error) {
	return f.repos, nil
}
func (f fakeRepos) Guard() *security.PathGuard { return f.guard }

const taskID = "1a2b3c4d-0000-0000-0000-000000000000"

func builtins(t *testing.T, d Deps) (*Registry, func(cmd string, args map[string]string, lang string) (Result, error)) {
	t.Helper()
	r := NewRegistry(&memHistory{}, nil, nil, time.Now)
	RegisterBuiltins(r, d)
	run := func(cmd string, args map[string]string, lang string) (Result, error) {
		req := ExecuteRequest{Command: cmd, Args: args, Language: lang}
		res, err := r.Execute(context.Background(), req, "phone")
		if err != nil || !res.NeedsConfirmation {
			return res, err
		}
		req.ConfirmToken = res.ConfirmToken
		return r.Execute(context.Background(), req, "phone")
	}
	return r, run
}

func TestBuiltinCommandsAreRegistered(t *testing.T) {
	r, _ := builtins(t, Deps{})
	var names []string
	for _, c := range r.List() {
		names = append(names, c.Name+":"+c.Permission)
	}
	want := "cancel_task:write,doctor:read,host_status:read,list_tasks:read,open_session:read,start_task:write,task_status:read,usage:read"
	if got := strings.Join(names, ","); got != want {
		t.Fatalf("commands = %s\nwant %s", got, want)
	}
}

func TestUsageCommand(t *testing.T) {
	cost := 1.25
	_, run := builtins(t, Deps{Usage: fakeUsage{totals: []usage.ProviderTotal{
		{Provider: "claude", Tasks: 2, InputTokens: 10, OutputTokens: 5, CacheReadTokens: 3, ReportedCostUSD: &cost},
		{Provider: "codex", Tasks: 1, InputTokens: 1, OutputTokens: 1},
	}}})
	res, err := run("usage", nil, "en")
	if err != nil {
		t.Fatal(err)
	}
	want := "claude: 2 tasks, 10 in / 5 out tokens (cache read 3), $1.2500 (partial: some sessions reported no cost)\n" +
		"codex: 1 tasks, 1 in / 1 out tokens (cache read 0), cost not reported"
	if res.Text != want {
		t.Errorf("text = %q\nwant %q", res.Text, want)
	}
	if totals, ok := res.Data.([]usage.ProviderTotal); !ok || len(totals) != 2 {
		t.Errorf("data = %#v", res.Data)
	}
	_, run = builtins(t, Deps{Usage: fakeUsage{}})
	if res, _ := run("usage", nil, "vi"); res.Text != "Chưa có dữ liệu sử dụng do nhà cung cấp báo cáo." {
		t.Errorf("empty vi text = %q", res.Text)
	}
}

func TestHostStatusCommand(t *testing.T) {
	_, run := builtins(t, Deps{Monitor: fakeHost{resource.Snapshot{Hostname: "mac", CPUPercent: 91.5, MemPercent: 40,
		DiskPercent: 60, ActiveSessions: 2, RunningTasks: 1, Exceeded: []string{"cpu"}}}})
	res, err := run("host_status", nil, "en")
	if err != nil {
		t.Fatal(err)
	}
	want := "mac online · CPU 91.5% · RAM 40.0% · Disk 60.0% · sessions 2 · running tasks 1\nAbove threshold: cpu"
	if res.Text != want {
		t.Errorf("text = %q\nwant %q", res.Text, want)
	}
}

func TestTaskCommands(t *testing.T) {
	tasks := &fakeTasks{tasks: []domain.Task{{ID: taskID, Title: "Fix login", Status: domain.StatusCreated, Provider: "claude",
		WorkingDir: "/r/app", SessionID: "sess-1", StatusReason: "waiting"}}}
	r, run := builtins(t, Deps{Tasks: tasks})
	ctx := context.Background()

	res, err := run("list_tasks", nil, "en")
	if err != nil || !tasks.listed.ActiveOnly || !strings.HasPrefix(res.Text, "1a2b3c4d  CREATED") {
		t.Errorf("list_tasks = %q %v (filter %+v)", res.Text, err, tasks.listed)
	}
	if ts, ok := res.Data.([]domain.Task); !ok || len(ts) != 1 {
		t.Errorf("list_tasks data = %#v", res.Data)
	}

	res, err = run("task_status", map[string]string{"task_id": "1a2b3c4d"}, "en")
	if err != nil || res.Text != "1a2b3c4d · Fix login\nStatus: CREATED · Agent: claude\nwaiting" ||
		res.Navigate == nil || res.Navigate.Tab != "work" || res.Navigate.TaskID != taskID {
		t.Errorf("task_status = %+v %v", res, err)
	}

	first, _ := r.Execute(ctx, ExecuteRequest{Command: "start_task", Args: map[string]string{"task_id": "1a2b3c4d"}}, "phone")
	if !first.NeedsConfirmation || !strings.HasPrefix(first.Text, "Start 1a2b3c4d “Fix login” with claude in /r/app?") || len(tasks.started) != 0 {
		t.Fatalf("start_task preview = %+v, started %v", first, tasks.started)
	}
	res, err = run("start_task", map[string]string{"task_id": "1a2b3c4d"}, "en")
	if err != nil || res.Text != "Fix login → RUNNING" || len(tasks.started) != 1 || tasks.started[0] != taskID+" by phone" {
		t.Errorf("start_task = %+v %v, started %v", res, err, tasks.started)
	}

	first, _ = r.Execute(ctx, ExecuteRequest{Command: "cancel_task", Args: map[string]string{"task_id": "1a2b3c4d"}, Language: "vi"}, "phone")
	if !strings.HasPrefix(first.Text, "Hủy 1a2b3c4d “Fix login” (đang CREATED)? Agent sẽ bị dừng.") {
		t.Errorf("cancel_task preview = %q", first.Text)
	}
	res, err = run("cancel_task", map[string]string{"task_id": "1a2b3c4d"}, "en")
	if err != nil || res.Text != "Fix login → CANCELLED" || len(tasks.canceled) != 1 {
		t.Errorf("cancel_task = %+v %v", res, err)
	}

	res, err = run("open_session", map[string]string{"task_id": "1a2b3c4d"}, "en")
	if err != nil || res.Text != "Opening terminal · SSH: tmux attach -t sess-1" || res.Navigate.Tab != "terminal" || res.Navigate.SessionID != "sess-1" {
		t.Errorf("open_session = %+v %v", res, err)
	}

	if _, err := run("task_status", map[string]string{"task_id": "ffffffff"}, "en"); err == nil {
		t.Error("unknown task accepted")
	}
	if _, err := run("start_task", map[string]string{"task_id": "ffffffff"}, "en"); err == nil {
		t.Error("start_task preview of an unknown task accepted")
	}
}

func TestOpenSessionWithoutSession(t *testing.T) {
	_, run := builtins(t, Deps{Tasks: &fakeTasks{tasks: []domain.Task{{ID: taskID}}}})
	if _, err := run("open_session", map[string]string{"task_id": "1a2b3c4d"}, "vi"); err == nil || err.Error() != "task này chưa có phiên terminal" {
		t.Fatalf("err = %v", err)
	}
}

func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@localhost"}, args...)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

// doctor reports a repository's health without changing it, and refuses paths outside
// the allowed roots.
func TestDoctorCommand(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(root, "app")
	os.MkdirAll(repo, 0o700)
	gitIn(t, repo, "init", "-q", "-b", "main")
	os.WriteFile(filepath.Join(repo, "README.md"), []byte("hi\n"), 0o600)
	gitIn(t, repo, "add", ".")
	gitIn(t, repo, "commit", "-q", "-m", "base")
	os.WriteFile(filepath.Join(repo, "new.txt"), []byte("x\n"), 0o600)
	plain := filepath.Join(root, "plain")
	os.MkdirAll(plain, 0o700)
	repos := fakeRepos{guard: security.NewPathGuard([]string{root}), repos: []domain.Repository{
		{ID: "1", Name: "app", Path: repo}, {ID: "2", Name: "plain", Path: plain}, {ID: "3", Name: "outside", Path: t.TempDir()},
	}}
	_, run := builtins(t, Deps{Workspace: repos})

	res, err := run("doctor", map[string]string{"repo": "app"}, "en")
	if err != nil {
		t.Fatal(err)
	}
	reports := res.Data.([]DoctorReport)
	if len(reports) != 1 || reports[0].Branch != "main" {
		t.Fatalf("reports = %+v", reports)
	}
	checks := map[string]DoctorCheck{}
	for _, c := range reports[0].Checks {
		checks[c.Name] = c
	}
	for name, want := range map[string]struct {
		ok     bool
		detail string
	}{
		"working tree":        {true, "0 changed, 1 untracked files"},
		"upstream":            {false, "no upstream branch configured"},
		"stashes":             {true, "0 stash entries"},
		"worktrees":           {true, "1 worktrees"},
		"agent context files": {true, "README.md"},
	} {
		if c := checks[name]; c.OK != want.ok || c.Detail != want.detail {
			t.Errorf("%s = %+v, want ok=%v %q", name, c, want.ok, want.detail)
		}
	}
	if !strings.HasSuffix(checks["last commit"].Detail, ")") || !strings.HasPrefix(res.Text, "app (main)\n") {
		t.Errorf("last commit %+v, text %q", checks["last commit"], res.Text)
	}

	res, _ = run("doctor", nil, "en")
	all := res.Data.([]DoctorReport)
	if len(all) != 3 || all[1].Checks[0].Name != "git" || all[2].Checks[0].Name != "path" || all[1].Checks[0].OK || all[2].Checks[0].OK {
		t.Errorf("all repositories = %+v", all)
	}
	if _, err := run("doctor", map[string]string{"repo": "nope"}, "en"); err == nil {
		t.Error("unregistered repository accepted")
	}
	_, run = builtins(t, Deps{Workspace: fakeRepos{guard: security.NewPathGuard(nil)}})
	if res, _ := run("doctor", nil, "en"); res.Text != "No repositories registered. Add one in the Work tab." {
		t.Errorf("no repositories: %q", res.Text)
	}
}

// A git call that fails or times out makes its check fail: doctor never reports a state it
// could not read as fine.
func TestDoctorReportsUnreadableChecksAsFailed(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	repo := filepath.Join(root, "app")
	os.MkdirAll(repo, 0o700)
	gitIn(t, repo, "init", "-q", "-b", "main")
	gitIn(t, repo, "commit", "-q", "--allow-empty", "-m", "base")
	slow := errors.New("git status took longer than 20s")
	repos := fakeRepos{guard: security.NewPathGuard([]string{root}), repos: []domain.Repository{{ID: "1", Name: "app", Path: repo}},
		gitFail: map[string]error{"status": slow, "stash": errors.New("fatal: bad\nmore"), "worktree": errors.New("x")}}
	_, run := builtins(t, Deps{Workspace: repos})
	res, err := run("doctor", map[string]string{"repo": "app"}, "en")
	if err != nil {
		t.Fatal(err)
	}
	checks := map[string]DoctorCheck{}
	for _, c := range res.Data.([]DoctorReport)[0].Checks {
		checks[c.Name] = c
	}
	for name, detail := range map[string]string{"working tree": "could not read: " + slow.Error(),
		"stashes": "could not read: fatal: bad", "worktrees": "could not read: x"} {
		if c := checks[name]; c.OK || c.Detail != detail {
			t.Errorf("%s = %+v, want failed with %q", name, c, detail)
		}
	}
}
