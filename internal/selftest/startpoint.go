package selftest

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vietnguyen87/v-agents/internal/api"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

// stepStartPoint: with default settings a task gets a worktree that starts from freshly
// fetched origin/master, not from the feature branch the main checkout has checked out, so
// its diff leaves that branch's work out; "Branch from" starts elsewhere; an unreachable
// remote still starts the task, from the local origin/master, with a base_fetch warning.
func stepStartPoint(sb *Sandbox) (string, error) {
	repo := filepath.Join(sb.Dir, "repos", "start-point")
	origin := filepath.Join(sb.Dir, "remotes", "start-point.git")
	if err := initRepoWithOrigin(repo, origin); err != nil {
		return "", err
	}
	// origin/master moves on after the main checkout's last fetch...
	pusher := filepath.Join(sb.Dir, "remotes", "start-point-pusher")
	if _, err := gitIn(sb.Dir, "clone", "-q", origin, pusher); err != nil {
		return "", err
	}
	fresh, err := commitIn(pusher, "upstream work")
	if err != nil {
		return "", err
	}
	if _, err := gitIn(pusher, "push", "-q", "origin", "HEAD:master"); err != nil {
		return "", err
	}
	// ...while the main checkout sits on a feature branch with a commit origin lacks.
	if _, err := gitIn(repo, "checkout", "-q", "-b", "feat/local"); err != nil {
		return "", err
	}
	feature, err := commitIn(repo, "local feature")
	if err != nil {
		return "", err
	}

	run := func(title string, extra map[string]any) (api.TaskDTO, error) {
		body := map[string]any{"title": title, "description": "scenario:quick", "provider": "mock",
			"category": "testing", "mode": "interactive", "working_dir": repo, "start": true}
		for k, v := range extra {
			body[k] = v
		}
		var t api.TaskDTO
		if _, err := sb.API("POST", "/api/v1/tasks", body, &t); err != nil {
			return t, err
		}
		return sb.WaitStatus(t.ID, 15*time.Second, domain.StatusCompleted)
	}

	a, err := run("Start point default", nil)
	if err != nil {
		return "", err
	}
	if a.Isolation != "worktree" || a.WorktreePath == "" {
		return "", fmt.Errorf("default isolation: %q, worktree %q; want a worktree", a.Isolation, a.WorktreePath)
	}
	if a.BaseCommit != fresh {
		return "", fmt.Errorf("default start %s, want freshly fetched origin/master %s (feature branch head %s)", a.BaseCommit, fresh, feature)
	}
	if has, err := diffHas(sb, a.ID, "feature.txt"); err != nil || has {
		return "", fmt.Errorf("the task's diff carries the main checkout's feature commit (err %v)", err)
	}
	if n, err := warnings(sb, a.ID); err != nil || n != 0 {
		return "", fmt.Errorf("default start warned %d times (err %v)", n, err)
	}

	b, err := run("Start point branch from", map[string]any{"branch_from": "feat/local"})
	if err != nil {
		return "", err
	}
	if b.BaseCommit != feature || b.BaseRef != "feat/local" {
		return "", fmt.Errorf("branch from feat/local started at %s (base_ref %q), want %s", b.BaseCommit, b.BaseRef, feature)
	}
	if code, _ := sb.API("POST", "/api/v1/tasks", map[string]any{"title": "bad", "provider": "mock", "working_dir": repo,
		"isolation": "worktree", "branch_from": "--upload-pack=x"}, nil); code != 400 {
		return "", fmt.Errorf("branch from starting with '-' returned %d, want 400", code)
	}

	if _, err := gitIn(repo, "remote", "set-url", "origin", filepath.Join(sb.Dir, "remotes", "unreachable.git")); err != nil {
		return "", err
	}
	start := time.Now()
	c, err := run("Start point offline", nil)
	if err != nil {
		return "", err
	}
	if c.BaseCommit != fresh {
		return "", fmt.Errorf("offline start %s, want the local origin/master %s", c.BaseCommit, fresh)
	}
	var inbox struct {
		Notifications []api.NotificationDTO `json:"notifications"`
	}
	sb.API("GET", "/api/v1/notifications?type=worktree.warning&task_id="+c.ID, nil, &inbox)
	if len(inbox.Notifications) != 1 || !strings.Contains(inbox.Notifications[0].Detail, "Fetch failed") ||
		!strings.Contains(inbox.Notifications[0].Detail, fresh[:10]) {
		return "", fmt.Errorf("want one base_fetch warning naming the reason and %s, got %+v", fresh[:10], inbox.Notifications)
	}
	return fmt.Sprintf("default task: worktree from fetched origin/master %s (main checkout on feat/local %s), diff without the feature commit; "+
		"branch_from feat/local → %s; '-' ref → 400; unreachable remote → started from local origin/master in %s with a base_fetch warning",
		fresh[:8], feature[:8], b.BaseCommit[:8], time.Since(start).Round(100*time.Millisecond)), nil
}

// commitIn commits a new file named after msg's last word ("local feature" → feature.txt)
// in dir and returns the commit.
func commitIn(dir, msg string) (string, error) {
	words := strings.Fields(msg)
	name := words[len(words)-1] + ".txt"
	if err := os.WriteFile(filepath.Join(dir, name), []byte(msg+"\n"), 0o600); err != nil {
		return "", err
	}
	if _, err := gitIn(dir, "add", name); err != nil {
		return "", err
	}
	if _, err := gitIn(dir, "commit", "-q", "-m", msg); err != nil {
		return "", err
	}
	return gitIn(dir, "rev-parse", "HEAD")
}

// diffHas reports whether the task's change list names path.
func diffHas(sb *Sandbox, id, path string) (bool, error) {
	var d struct {
		Files []struct{ Path string } `json:"files"`
	}
	if _, err := sb.API("GET", "/api/v1/tasks/"+id+"/diff", nil, &d); err != nil {
		return false, err
	}
	for _, f := range d.Files {
		if f.Path == path {
			return true, nil
		}
	}
	return false, nil
}

// warnings counts the task's worktree warnings in the Inbox.
func warnings(sb *Sandbox, id string) (int, error) {
	var inbox struct {
		Notifications []api.NotificationDTO `json:"notifications"`
	}
	if _, err := sb.API("GET", "/api/v1/notifications?type=worktree.warning&task_id="+id, nil, &inbox); err != nil {
		return 0, err
	}
	return len(inbox.Notifications), nil
}
