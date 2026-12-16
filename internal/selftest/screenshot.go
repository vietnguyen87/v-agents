package selftest

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/notification"
	"github.com/vietnguyen87/v-agents/internal/snapshot"
	"github.com/vietnguyen87/v-agents/internal/task"
)

// Screenshot runs a sandbox with a few real mock-agent tasks in different states
// and renders the Work tab to a PNG.
func Screenshot(path, exe, version string, web fs.FS) error {
	sb, err := NewSandbox(exe, version, web)
	if err != nil {
		return err
	}
	defer sb.Close()
	type job struct {
		title, category, mode, scenario string
		want                            domain.TaskStatus
	}
	jobs := []job{
		{"Fix flaky login test", "debugging", "interactive", "approve", domain.StatusWaitingForApproval},
		{"Review payment refactor", "code_review", "interactive", "idle", domain.StatusWaitingForInput},
		{"Nightly dependency audit", "research", "headless", "long", domain.StatusRunning},
		{"Update API docs", "documentation", "headless", "quick", domain.StatusCompleted},
	}
	for _, j := range jobs {
		t, err := sb.CreateTask(j.title, j.category, j.mode, j.scenario)
		if err != nil {
			return err
		}
		if _, err := sb.WaitStatus(t.ID, 15*time.Second, j.want); err != nil {
			return err
		}
	}
	sb.App.Monitor.Sample(context.Background())
	img := snapshot.Render(collect(sb, "Sandbox run with the built-in mock agent (no AI provider contacted)"))
	if dir := filepath.Dir(path); dir != "" {
		os.MkdirAll(dir, 0o755)
	}
	return snapshot.Save(img, path)
}

// collect gathers render data straight from the daemon's modules.
func collect(sb *Sandbox, footer string) snapshot.Data {
	a := sb.App
	snap := a.Monitor.Last()
	d := snapshot.Data{Profile: "This host · localhost", Connected: true, CPU: snap.CPUPercent, Mem: snap.MemPercent, Disk: snap.DiskPercent,
		Running: a.Tasks.RunningTaskCount(), Max: a.Tasks.MaxConcurrent(), Sessions: a.Tasks.ActiveSessionCount(),
		Unread: int(a.Inbox.UnreadCount(context.Background())), Footer: footer}
	tasks, _ := a.Tasks.List(context.Background(), task.ListFilter{Limit: 6})
	for _, t := range tasks {
		where := t.WorkingDir
		if t.WorktreePath != "" {
			where = "worktree " + filepath.Base(t.WorktreePath)
		} else {
			where = filepath.Base(where)
		}
		branch := ""
		if t.Branch != "" {
			branch = " · branch " + t.Branch
		}
		d.Tasks = append(d.Tasks, snapshot.TaskRow{Title: t.Title, Status: string(t.Status),
			Meta1: fmt.Sprintf("%s · %s · %s · #%s", t.Provider, t.Category, t.Mode, t.ID[:8]),
			Meta2: where + branch + " · " + ago(t.LastActivityAt)})
	}
	notes, _ := a.Inbox.List(context.Background(), notification.Filter{Limit: 2})
	for _, n := range notes {
		d.Notes = append(d.Notes, snapshot.NoteRow{Message: n.Message, Meta: n.Type + " · " + ago(n.CreatedAt), Severity: n.Severity})
	}
	return d
}

func ago(t time.Time) string {
	s := time.Since(t)
	switch {
	case s < time.Minute:
		return fmt.Sprintf("active %ds ago", int(s.Seconds()))
	case s < time.Hour:
		return fmt.Sprintf("active %dm ago", int(s.Minutes()))
	default:
		return fmt.Sprintf("active %dh ago", int(s.Hours()))
	}
}
