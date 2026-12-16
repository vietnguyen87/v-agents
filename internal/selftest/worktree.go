package selftest

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/vietnguyen87/v-agents/internal/api"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

// worktreeResult is the archive / worktree-remove response: the task plus what happened
// to its worktree.
type worktreeResult struct {
	api.TaskDTO
	Worktree *struct {
		Removed       bool   `json:"removed"`
		KeptReason    string `json:"kept_reason"`
		BranchDeleted bool   `json:"branch_deleted"`
	} `json:"worktree"`
}

type worktreePreview struct {
	Exists   bool                             `json:"exists"`
	Blockers []struct{ Kind, Message string } `json:"blockers"`
	Losses   []struct{ Path, Kind string }    `json:"losses"`
	LossHash string                           `json:"loss_hash"`
}

func (s *Sandbox) createWorktreeTask(title, description string) (api.TaskDTO, error) {
	var t api.TaskDTO
	_, err := s.API("POST", "/api/v1/tasks", map[string]any{
		"title": title, "description": description, "provider": "mock", "category": "testing",
		"mode": "interactive", "working_dir": s.Repo, "isolation": "worktree", "start": true,
	}, &t)
	return t, err
}

// finishWaiting marks a task that is waiting for input done.
func (s *Sandbox) finishWaiting(id string) error {
	if _, err := s.WaitStatus(id, 15*time.Second, domain.StatusWaitingForInput); err != nil {
		return err
	}
	if _, err := s.API("POST", "/api/v1/tasks/"+id+"/complete", nil, nil); err != nil {
		return err
	}
	_, err := s.WaitStatus(id, 5*time.Second, domain.StatusCompleted)
	return err
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

// stepWorktreeLifecycle: a worktree task gets the repository's .worktreeinclude files; on
// archive a worktree that loses nothing is removed with its empty branch, one with agent
// reports is kept until the user confirms that exact loss list (a stale confirmation is a
// 409), uncommitted work blocks removal, and resume recreates a removed worktree.
func stepWorktreeLifecycle(sb *Sandbox) (string, error) {
	// Local files the way a developer keeps them: ignored through a global-style excludes file.
	excl := filepath.Join(sb.Dir, "exclude")
	if err := os.WriteFile(excl, []byte(".env\nplans/\n.worktreeinclude\n"), 0o600); err != nil {
		return "", err
	}
	if out, err := exec.Command("git", "-C", sb.Repo, "config", "core.excludesFile", excl).CombinedOutput(); err != nil {
		return "", fmt.Errorf("git config: %v %s", err, out)
	}
	for name, body := range map[string]string{".env": "TOKEN=selftest\n", ".worktreeinclude": "# local files\n.env\n"} {
		if err := os.WriteFile(filepath.Join(sb.Repo, name), []byte(body), 0o600); err != nil {
			return "", err
		}
	}

	// 1–2. Copy in; archive of a worktree that loses nothing removes it and its branch.
	a, err := sb.createWorktreeTask("Worktree clean", "scenario:quick")
	if err != nil {
		return "", err
	}
	if a, err = sb.WaitStatus(a.ID, 15*time.Second, domain.StatusCompleted); err != nil {
		return "", err
	}
	if a.WorktreePath == "" || !exists(filepath.Join(a.WorktreePath, ".env")) {
		return "", fmt.Errorf("worktree %q did not get .env from .worktreeinclude", a.WorktreePath)
	}
	var res worktreeResult
	if _, err := sb.API("POST", "/api/v1/tasks/"+a.ID+"/archive", nil, &res); err != nil {
		return "", err
	}
	if res.Worktree == nil || !res.Worktree.Removed || !res.Worktree.BranchDeleted || exists(a.WorktreePath) || res.WorktreeRemovedAt == nil {
		return "", fmt.Errorf("clean worktree not removed with its branch: %+v", res.Worktree)
	}

	// 3–4. Agent reports in an ignored folder: kept on a plain archive, removed only with
	// the hash of the list the user saw.
	b, err := sb.createWorktreeTask("Worktree with reports", "scenario:write_files files:plans/r.md")
	if err != nil {
		return "", err
	}
	if err := sb.finishWaiting(b.ID); err != nil {
		return "", err
	}
	res = worktreeResult{}
	if _, err := sb.API("POST", "/api/v1/tasks/"+b.ID+"/archive", nil, &res); err != nil {
		return "", err
	}
	if res.Worktree == nil || res.Worktree.Removed || res.Worktree.KeptReason != "unconfirmed_losses" {
		return "", fmt.Errorf("worktree with reports not kept on archive: %+v", res.Worktree)
	}
	var inbox struct {
		Notifications []api.NotificationDTO `json:"notifications"`
	}
	sb.API("GET", "/api/v1/notifications?type=worktree.warning&task_id="+b.ID, nil, &inbox)
	if len(inbox.Notifications) != 1 || !strings.Contains(inbox.Notifications[0].Detail, "plans/") {
		return "", fmt.Errorf("want one worktree.warning naming plans/, got %+v", inbox.Notifications)
	}
	var p worktreePreview
	if _, err := sb.API("GET", "/api/v1/tasks/"+b.ID+"/worktree", nil, &p); err != nil {
		return "", err
	}
	if len(p.Losses) != 1 || p.Losses[0].Path != "plans/" {
		return "", fmt.Errorf("preview losses %+v", p.Losses)
	}
	if code, _ := sb.API("POST", "/api/v1/tasks/"+b.ID+"/worktree/remove", map[string]any{"loss_hash": "stale"}, nil); code != 409 {
		return "", fmt.Errorf("stale loss_hash returned %d, want 409", code)
	}
	res = worktreeResult{}
	if _, err := sb.API("POST", "/api/v1/tasks/"+b.ID+"/worktree/remove", map[string]any{"loss_hash": p.LossHash}, &res); err != nil {
		return "", err
	}
	if res.Worktree == nil || !res.Worktree.Removed || exists(b.WorktreePath) {
		return "", fmt.Errorf("confirmed removal: %+v", res.Worktree)
	}

	// 5. Resume recreates a removed worktree at the same path, with the include files.
	// (The startup scenario sends no hook before its prompt, so the task restarts in a new
	// session: the mock cannot resume a conversation.)
	c, err := sb.createWorktreeTask("Worktree resumed", "scenario:startup")
	if err != nil {
		return "", err
	}
	if c, err = sb.WaitStatus(c.ID, 10*time.Second, domain.StatusWaitingForApproval); err != nil {
		return "", err
	}
	if _, err := sb.API("POST", "/api/v1/tasks/"+c.ID+"/cancel", nil, nil); err != nil {
		return "", err
	}
	res = worktreeResult{}
	if _, err := sb.API("POST", "/api/v1/tasks/"+c.ID+"/archive", nil, &res); err != nil {
		return "", err
	}
	if res.Worktree == nil || !res.Worktree.Removed {
		return "", fmt.Errorf("cancelled task's worktree not removed: %+v", res.Worktree)
	}
	if _, err := sb.API("POST", "/api/v1/tasks/"+c.ID+"/resume", nil, nil); err != nil {
		return "", err
	}
	resumed, err := sb.WaitStatus(c.ID, 10*time.Second, domain.StatusWaitingForApproval)
	if err != nil {
		return "", err
	}
	if resumed.WorktreeRemovedAt != nil || resumed.WorkingDir != c.WorktreePath || !exists(filepath.Join(c.WorktreePath, ".env")) {
		return "", fmt.Errorf("resume did not recreate the worktree at %s with .env", c.WorktreePath)
	}
	sb.API("POST", "/api/v1/tasks/"+c.ID+"/cancel", nil, nil)

	// 6. Uncommitted work blocks removal; archive keeps the worktree.
	d, err := sb.createWorktreeTask("Worktree with uncommitted work", "scenario:write_files files:notes.txt")
	if err != nil {
		return "", err
	}
	if err := sb.finishWaiting(d.ID); err != nil {
		return "", err
	}
	p = worktreePreview{}
	if _, err := sb.API("GET", "/api/v1/tasks/"+d.ID+"/worktree", nil, &p); err != nil {
		return "", err
	}
	if len(p.Blockers) != 1 || p.Blockers[0].Kind != "uncommitted" {
		return "", fmt.Errorf("preview blockers %+v", p.Blockers)
	}
	if code, _ := sb.API("POST", "/api/v1/tasks/"+d.ID+"/worktree/remove", map[string]any{"loss_hash": p.LossHash}, nil); code != 409 {
		return "", fmt.Errorf("removal of a blocked worktree returned %d, want 409", code)
	}
	res = worktreeResult{}
	if _, err := sb.API("POST", "/api/v1/tasks/"+d.ID+"/archive", map[string]any{"remove_worktree": true, "loss_hash": p.LossHash}, &res); err != nil {
		return "", err
	}
	if res.Worktree == nil || res.Worktree.KeptReason != "blockers" || !exists(filepath.Join(d.WorktreePath, "notes.txt")) {
		return "", errors.New("archive of a blocked worktree did not keep it with its file")
	}
	return "worktree got .env from .worktreeinclude; clean archive removed worktree + empty branch; " +
		"plans/ report kept on archive (Inbox worktree_kept), stale hash → 409, confirmed hash → removed; " +
		"resume recreated the worktree at the same path with .env; untracked file → blocker, remove → 409, archive kept it", nil
}
