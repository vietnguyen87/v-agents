package selftest

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/vietnguyen87/v-agents/internal/api"
	"github.com/vietnguyen87/v-agents/internal/domain"
)

// sandboxVerifyCommand is the sandbox repository's configured verify command: it passes,
// and fails printing the FAIL file when one exists in the work tree.
const sandboxVerifyCommand = "sleep 1; if [ -e FAIL ]; then cat FAIL; exit 3; fi; echo verified"

type verifyCheck struct {
	Source, Kind, Check, Result string
	ExitCode                    *int   `json:"exit_code"`
	OutputTail                  string `json:"output_tail"`
	Stale                       *bool  `json:"stale"`
}

// stepVerify: hostd runs the sandbox repository's configured verify command itself in a
// finished task's worktree. A request that names a command is refused; a second request
// while one runs is a 409; a passing and a failing run are stored with source hostd (the
// failure's output tail redacted); the start is audited as task.verify with the client.
func stepVerify(sb *Sandbox) (string, error) {
	var repo struct {
		ID string `json:"id"`
	}
	if _, err := sb.API("POST", "/api/v1/repositories", map[string]any{"path": sb.Repo, "name": "demo-service"}, &repo); err != nil {
		return "", err
	}
	var t api.TaskDTO
	if _, err := sb.API("POST", "/api/v1/tasks", map[string]any{"title": "Verify", "description": "scenario:quick", "provider": "mock",
		"category": "testing", "mode": "interactive", "repository_id": repo.ID, "isolation": "worktree", "start": true}, &t); err != nil {
		return "", err
	}
	t, err := sb.WaitStatus(t.ID, 15*time.Second, domain.StatusCompleted)
	if err != nil {
		return "", err
	}
	if t.WorktreePath == "" {
		return "", errors.New("the task got no worktree")
	}
	path := "/api/v1/tasks/" + t.ID + "/verify"
	if code, _ := sb.API("POST", path, map[string]any{"command": "touch chosen-by-request"}, nil); code != 400 {
		return "", fmt.Errorf("a request naming a command returned %d, want 400", code)
	}

	pass, err := verifyOnce(sb, t.ID, true)
	if err != nil {
		return "", err
	}
	if pass.Result != "pass" || pass.ExitCode == nil || *pass.ExitCode != 0 || pass.OutputTail != "" || pass.Stale == nil || *pass.Stale {
		return "", fmt.Errorf("passing run stored as %+v", pass)
	}
	secret := "pat_" + strings.Repeat("v", 24)
	if err := os.WriteFile(filepath.Join(t.WorktreePath, "FAIL"), []byte("broken\ntoken "+secret+"\n"), 0o600); err != nil {
		return "", err
	}
	fail, err := verifyOnce(sb, t.ID, false)
	if err != nil {
		return "", err
	}
	if fail.Result != "fail" || fail.ExitCode == nil || *fail.ExitCode != 3 || !strings.Contains(fail.OutputTail, "broken") ||
		strings.Contains(fail.OutputTail, secret) || !strings.Contains(fail.OutputTail, "[REDACTED]") {
		return "", fmt.Errorf("failing run stored as %+v", fail)
	}
	if _, err := os.Stat(filepath.Join(t.WorktreePath, "chosen-by-request")); err == nil {
		return "", errors.New("the command a request named ran")
	}

	var audit struct {
		Audit []struct{ Actor, Action, Target string } `json:"audit"`
	}
	if _, err := sb.API("GET", "/api/v1/audit", nil, &audit); err != nil {
		return "", err
	}
	runs := 0
	for _, a := range audit.Audit {
		if a.Action == "task.verify" && a.Target == t.ID && strings.HasPrefix(a.Actor, "bootstrap") {
			runs++
		}
	}
	if runs != 2 {
		return "", fmt.Errorf("%d task.verify audit entries with the client as actor, want 2", runs)
	}
	return fmt.Sprintf("command in the body → 400; second request while running → 409; pass (exit 0, not stale) and fail "+
		"(exit 3, tail redacted) stored with source hostd in the task's worktree; %d runs audited as task.verify", runs), nil
}

// verifyOnce starts a verify run, checks that a second request is refused while it runs, and
// returns the hostd check once the run is stored. checkConflict asks for the second request.
func verifyOnce(sb *Sandbox, taskID string, checkConflict bool) (verifyCheck, error) {
	path := "/api/v1/tasks/" + taskID + "/verify"
	var run struct {
		ID, Source, Check string
	}
	if code, err := sb.API("POST", path, nil, &run); err != nil || code != 202 || run.Source != "hostd" || run.Check != sandboxVerifyCommand {
		return verifyCheck{}, fmt.Errorf("start: %d %+v %v", code, run, err)
	}
	if checkConflict {
		if code, _ := sb.API("POST", path, nil, nil); code != 409 {
			return verifyCheck{}, fmt.Errorf("a second request while the run is in progress returned %d, want 409", code)
		}
	}
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		var l struct {
			Checks []verifyCheck `json:"checks"`
			Verify *struct {
				Running bool `json:"running"`
			} `json:"verify"`
		}
		if _, err := sb.API("GET", "/api/v1/tasks/"+taskID+"/checks", nil, &l); err != nil {
			return verifyCheck{}, err
		}
		if l.Verify == nil {
			return verifyCheck{}, errors.New("the check list does not name the repository's verify command")
		}
		if !l.Verify.Running {
			for _, c := range l.Checks {
				if c.Source == "hostd" {
					return c, nil
				}
			}
			return verifyCheck{}, fmt.Errorf("the run ended but no hostd check is listed: %+v", l.Checks)
		}
		time.Sleep(150 * time.Millisecond)
	}
	return verifyCheck{}, errors.New("the verify run did not finish in 20 s")
}
