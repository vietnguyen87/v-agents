package command

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/task"
)

// Deps are the modules the built-in commands use.
type Deps struct {
	Tasks     Tasks
	Usage     Usage
	Monitor   Host
	Workspace Repositories
}

// RegisterBuiltins registers the initial command set.
func RegisterBuiltins(r *Registry, d Deps) {
	taskParam := []Param{{Name: "task_id", Type: "task_id", Required: true, Description: "task ID or its first 8 characters"}}

	r.Register(Command{Name: "usage", Permission: PermRead, Description: "Show provider-reported agent usage and cost.",
		Examples: []string{"how much did agents cost today?", "chi phí sử dụng hôm nay"},
		Handler: func(ctx context.Context, c Context) (Result, error) {
			totals, err := d.Usage.Summary(ctx, time.Time{})
			if err != nil {
				return Result{}, err
			}
			if len(totals) == 0 {
				return Result{Text: c.T("No provider-reported usage recorded yet.", "Chưa có dữ liệu sử dụng do nhà cung cấp báo cáo."), Data: totals}, nil
			}
			var b strings.Builder
			for _, t := range totals {
				cost := c.T("cost not reported", "không có chi phí")
				if t.ReportedCostUSD != nil {
					cost = fmt.Sprintf("$%.4f", *t.ReportedCostUSD)
					if !t.CostComplete {
						cost += c.T(" (partial: some sessions reported no cost)", " (một phần: vài phiên không báo chi phí)")
					}
				}
				fmt.Fprintf(&b, "%s: %d %s, %d in / %d out tokens (cache read %d), %s\n", t.Provider, t.Tasks, c.T("tasks", "task"),
					t.InputTokens, t.OutputTokens, t.CacheReadTokens, cost)
			}
			return Result{Text: strings.TrimSpace(b.String()), Data: totals}, nil
		}})

	r.Register(Command{Name: "host_status", Permission: PermRead, Description: "Check host availability and resources.",
		Examples: []string{"how is the host doing?", "tình trạng máy chủ"},
		Handler: func(ctx context.Context, c Context) (Result, error) {
			s := d.Monitor.Last()
			text := fmt.Sprintf("%s %s · CPU %.1f%% · RAM %.1f%% · %s %.1f%% · %s %d · %s %d",
				s.Hostname, c.T("online", "đang hoạt động"), s.CPUPercent, s.MemPercent, c.T("Disk", "Ổ đĩa"), s.DiskPercent,
				c.T("sessions", "phiên"), s.ActiveSessions, c.T("running tasks", "task đang chạy"), s.RunningTasks)
			if len(s.Exceeded) > 0 {
				text += "\n" + c.T("Above threshold: ", "Vượt ngưỡng: ") + strings.Join(s.Exceeded, ", ")
			}
			return Result{Text: text, Data: s}, nil
		}})

	r.Register(Command{Name: "list_tasks", Permission: PermRead, Description: "List active tasks.",
		Examples: []string{"what is running?", "danh sách task đang chạy"},
		Handler: func(ctx context.Context, c Context) (Result, error) {
			ts, err := d.Tasks.List(ctx, task.ListFilter{ActiveOnly: true})
			if err != nil {
				return Result{}, err
			}
			if len(ts) == 0 {
				return Result{Text: c.T("No active tasks.", "Không có task nào đang hoạt động."), Data: ts}, nil
			}
			var b strings.Builder
			for _, t := range ts {
				fmt.Fprintf(&b, "%s  %-20s %s (%s)\n", t.ID[:8], t.Status, t.Title, t.Provider)
			}
			return Result{Text: strings.TrimSpace(b.String()), Data: ts}, nil
		}})

	r.Register(Command{Name: "task_status", Permission: PermRead, Description: "Inspect one task.", Params: taskParam,
		Examples: []string{"status of task 1a2b3c4d", "trạng thái task 1a2b3c4d"},
		Handler: func(ctx context.Context, c Context) (Result, error) {
			t, err := d.Tasks.FindByPrefix(ctx, c.Args["task_id"])
			if err != nil {
				return Result{}, err
			}
			text := fmt.Sprintf("%s · %s\n%s: %s · %s: %s", t.ID[:8], t.Title, c.T("Status", "Trạng thái"), t.Status, c.T("Agent", "Agent"), t.Provider)
			if t.StatusReason != "" {
				text += "\n" + t.StatusReason
			}
			return Result{Text: text, Data: t, Navigate: &Navigate{Tab: "work", TaskID: t.ID}}, nil
		}})

	r.Register(Command{Name: "start_task", Permission: PermWrite, Description: "Start a created task.", Params: taskParam,
		Examples: []string{"start task 1a2b3c4d", "bắt đầu task 1a2b3c4d"},
		Preview: func(ctx context.Context, c Context) (string, error) {
			t, err := d.Tasks.FindByPrefix(ctx, c.Args["task_id"])
			if err != nil {
				return "", err
			}
			return fmt.Sprintf(c.T("Start %s “%s” with %s in %s?", "Bắt đầu %s “%s” bằng %s tại %s?"), t.ID[:8], t.Title, t.Provider, t.WorkingDir), nil
		},
		Handler: func(ctx context.Context, c Context) (Result, error) {
			t, err := d.Tasks.FindByPrefix(ctx, c.Args["task_id"])
			if err != nil {
				return Result{}, err
			}
			t, err = d.Tasks.Start(context.WithoutCancel(ctx), t.ID, c.Actor)
			if err != nil {
				return Result{}, err
			}
			return Result{Text: fmt.Sprintf("%s → %s", t.Title, t.Status), Data: t, Navigate: &Navigate{Tab: "work", TaskID: t.ID}}, nil
		}})

	r.Register(Command{Name: "cancel_task", Permission: PermWrite, Description: "Cancel a task and stop its agent.", Params: taskParam,
		Examples: []string{"cancel task 1a2b3c4d", "hủy task 1a2b3c4d"},
		Preview: func(ctx context.Context, c Context) (string, error) {
			t, err := d.Tasks.FindByPrefix(ctx, c.Args["task_id"])
			if err != nil {
				return "", err
			}
			return fmt.Sprintf(c.T("Cancel %s “%s” (currently %s)? The agent will be stopped.", "Hủy %s “%s” (đang %s)? Agent sẽ bị dừng."), t.ID[:8], t.Title, t.Status), nil
		},
		Handler: func(ctx context.Context, c Context) (Result, error) {
			t, err := d.Tasks.FindByPrefix(ctx, c.Args["task_id"])
			if err != nil {
				return Result{}, err
			}
			t, err = d.Tasks.Cancel(context.WithoutCancel(ctx), t.ID, c.Actor)
			if err != nil {
				return Result{}, err
			}
			return Result{Text: fmt.Sprintf("%s → %s", t.Title, t.Status), Data: t}, nil
		}})

	r.Register(Command{Name: "open_session", Permission: PermRead, Description: "Open a task's managed terminal session.", Params: taskParam,
		Examples: []string{"open terminal for 1a2b3c4d", "mở phiên 1a2b3c4d"},
		Handler: func(ctx context.Context, c Context) (Result, error) {
			t, err := d.Tasks.FindByPrefix(ctx, c.Args["task_id"])
			if err != nil {
				return Result{}, err
			}
			if t.SessionID == "" {
				return Result{}, fmt.Errorf("%s", c.T("this task has no terminal session yet", "task này chưa có phiên terminal"))
			}
			live, err := d.Tasks.LiveSession(ctx, t.SessionID)
			if err != nil {
				return Result{}, err
			}
			return Result{Text: c.T("Opening terminal · SSH: ", "Mở terminal · SSH: ") + live.AttachCommand, Data: live,
				Navigate: &Navigate{Tab: "terminal", TaskID: t.ID, SessionID: t.SessionID}}, nil
		}})

	r.Register(Command{Name: "doctor", Permission: PermRead, Description: "Read-only repository health check.",
		Params:   []Param{{Name: "repo", Type: "repo", Required: false, Description: "registered repository name (default: all)"}},
		Examples: []string{"doctor api-server", "kiểm tra repo api-server"},
		Handler: func(ctx context.Context, c Context) (Result, error) {
			var repos []domain.Repository
			if name := c.Args["repo"]; name != "" {
				r, err := d.Workspace.FindRepository(ctx, name)
				if err != nil {
					return Result{}, err
				}
				repos = append(repos, r)
			} else {
				all, err := d.Workspace.ListRepositories(ctx)
				if err != nil {
					return Result{}, err
				}
				repos = all
			}
			if len(repos) == 0 {
				return Result{Text: c.T("No repositories registered. Add one in the Work tab.", "Chưa đăng ký repo nào. Thêm repo ở tab Work.")}, nil
			}
			var reports []DoctorReport
			var b strings.Builder
			for _, repo := range repos {
				rep := Doctor(d.Workspace, repo)
				reports = append(reports, rep)
				fmt.Fprintf(&b, "%s (%s)\n", repo.Name, rep.Branch)
				for _, ch := range rep.Checks {
					mark := "✓"
					if !ch.OK {
						mark = "!"
					}
					fmt.Fprintf(&b, "  %s %s: %s\n", mark, ch.Name, ch.Detail)
				}
			}
			return Result{Text: strings.TrimSpace(b.String()), Data: reports}, nil
		}})
}

// DoctorCheck is one health check line.
type DoctorCheck struct {
	Name   string `json:"name"`
	OK     bool   `json:"ok"`
	Detail string `json:"detail"`
}

// DoctorReport is the read-only health of one repository.
type DoctorReport struct {
	Repository string        `json:"repository"`
	Branch     string        `json:"branch"`
	Checks     []DoctorCheck `json:"checks"`
}

// unreadable is a failed check for a git call that did not answer (error, timeout): the
// state is unknown, so it is not reported as fine.
func unreadable(name string, err error) DoctorCheck {
	msg, _, _ := strings.Cut(strings.TrimSpace(err.Error()), "\n")
	return DoctorCheck{name, false, "could not read: " + msg}
}

// Doctor inspects a repository without modifying it (no fetch, no writes).
func Doctor(ws Repositories, repo domain.Repository) DoctorReport {
	rep := DoctorReport{Repository: repo.Name}
	path, err := ws.Guard().Check(repo.Path)
	if err != nil {
		rep.Checks = append(rep.Checks, DoctorCheck{"path", false, err.Error()})
		return rep
	}
	if !ws.IsGitRepo(path) {
		rep.Checks = append(rep.Checks, DoctorCheck{"git", false, "not a git repository"})
		return rep
	}
	rep.Branch = ws.CurrentBranch(path)
	if status, err := ws.Git(path, "status", "--porcelain"); err != nil {
		rep.Checks = append(rep.Checks, unreadable("working tree", err))
	} else {
		changed := 0
		untracked := 0
		for _, l := range strings.Split(strings.TrimSpace(status), "\n") {
			switch {
			case l == "":
			case strings.HasPrefix(l, "??"):
				untracked++
			default:
				changed++
			}
		}
		rep.Checks = append(rep.Checks, DoctorCheck{"working tree", changed == 0, fmt.Sprintf("%d changed, %d untracked files", changed, untracked)})
	}
	if out, err := ws.Git(path, "rev-list", "--left-right", "--count", "@{u}...HEAD"); err == nil {
		f := strings.Fields(out)
		if len(f) == 2 {
			rep.Checks = append(rep.Checks, DoctorCheck{"upstream", f[0] == "0", fmt.Sprintf("%s behind, %s ahead (as of last fetch)", f[0], f[1])})
		}
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{"upstream", false, "no upstream branch configured"})
	}
	if out, err := ws.Git(path, "log", "-1", "--format=%h %s (%cr)"); err == nil {
		rep.Checks = append(rep.Checks, DoctorCheck{"last commit", true, strings.TrimSpace(out)})
	}
	if stash, err := ws.Git(path, "stash", "list"); err != nil {
		rep.Checks = append(rep.Checks, unreadable("stashes", err))
	} else {
		n := 0
		if s := strings.TrimSpace(stash); s != "" {
			n = len(strings.Split(s, "\n"))
		}
		rep.Checks = append(rep.Checks, DoctorCheck{"stashes", n == 0, fmt.Sprintf("%d stash entries", n)})
	}
	if wt, err := ws.Git(path, "worktree", "list", "--porcelain"); err != nil {
		rep.Checks = append(rep.Checks, unreadable("worktrees", err))
	} else {
		rep.Checks = append(rep.Checks, DoctorCheck{"worktrees", true, fmt.Sprintf("%d worktrees", strings.Count(wt, "worktree "))})
	}
	var ctx []string
	for _, f := range []string{"CLAUDE.md", "AGENTS.md", "README.md"} {
		if _, err := os.Stat(filepath.Join(path, f)); err == nil {
			ctx = append(ctx, f)
		}
	}
	rep.Checks = append(rep.Checks, DoctorCheck{"agent context files", len(ctx) > 0, nonEmptyJoin(ctx, "none of CLAUDE.md, AGENTS.md, README.md")})
	return rep
}

func nonEmptyJoin(s []string, fallback string) string {
	if len(s) == 0 {
		return fallback
	}
	return strings.Join(s, ", ")
}
