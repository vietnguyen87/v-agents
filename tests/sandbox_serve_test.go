package tests

import (
	"bufio"
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/api"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/selftest"
)

// TestSandboxServe starts `hostd --sandbox-serve`, reads its JSON line, runs one mock
// task through the API, then stops it with SIGTERM and checks the sandbox is removed.
func TestSandboxServe(t *testing.T) {
	exe := buildHostd(t)
	cmd := exec.Command(exe, "--sandbox-serve")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	// hostd's stderr goes to a file: reading it while exec still copies would race.
	errFile := filepath.Join(t.TempDir(), "stderr")
	ef, err := os.Create(errFile)
	if err != nil {
		t.Fatal(err)
	}
	defer ef.Close()
	cmd.Stderr = ef
	stderr := func() string { b, _ := os.ReadFile(errFile); return string(b) }
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	exited := false
	// On a failed run, stop hostd the graceful way so it still removes its sandbox.
	t.Cleanup(func() {
		if exited {
			return
		}
		cmd.Process.Signal(syscall.SIGTERM)
		select {
		case <-done:
		case <-time.After(15 * time.Second):
			cmd.Process.Kill()
			<-done
		}
	})

	line, err := bufio.NewReader(stdout).ReadBytes('\n')
	if err != nil {
		t.Fatalf("no info line: %v; stderr: %s", err, stderr())
	}
	var info selftest.ServeInfo
	if err := json.Unmarshal(line, &info); err != nil || info.URL == "" || info.Token == "" || info.Repo == "" {
		t.Fatalf("bad info line %q: %v", line, err)
	}
	sandboxDir := filepath.Dir(filepath.Dir(info.Repo))

	resp, err := http.Get(info.URL + "/health")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/health: %d", resp.StatusCode)
	}

	var task api.TaskDTO
	call(t, info, "POST", "/api/v1/tasks", map[string]any{
		"title": "Sandbox serve", "description": "scenario:quick", "provider": "mock", "category": "testing",
		"mode": "interactive", "working_dir": info.Repo, "isolation": "auto", "start": true,
	}, &task)
	deadline := time.Now().Add(20 * time.Second)
	for task.Status != domain.StatusCompleted {
		if time.Now().After(deadline) {
			t.Fatalf("task stayed %s: %s", task.Status, task.StatusReason)
		}
		time.Sleep(150 * time.Millisecond)
		var d struct {
			Task api.TaskDTO `json:"task"`
		}
		call(t, info, "GET", "/api/v1/tasks/"+task.ID, nil, &d)
		task = d.Task
	}

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		exited = true
		if err != nil {
			t.Fatalf("hostd exited with %v; stderr: %s", err, stderr())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("hostd did not exit after SIGTERM")
	}
	if _, err := os.Stat(sandboxDir); !os.IsNotExist(err) {
		t.Fatalf("sandbox dir %s left behind (%v)", sandboxDir, err)
	}
}

func call(t *testing.T, info selftest.ServeInfo, method, path string, body, out any) {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, info.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+info.Token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		t.Fatalf("%s %s: %d", method, path, resp.StatusCode)
	}
	if out != nil {
		if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
			t.Fatal(err)
		}
	}
}
