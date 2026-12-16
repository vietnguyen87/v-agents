// Package tests holds end-to-end tests that build the real hostd binary and drive
// it through its HTTP and WebSocket API with the deterministic mock agent in a
// private tmux server. They need git and tmux; no AI provider is contacted.
package tests

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/vietnguyen87/v-agents/internal/selftest"
)

// buildHostd builds the real binary for the tests here. They take about a minute together,
// so `go test -short` (the fast gate tier) skips them.
func buildHostd(t *testing.T) string {
	t.Helper()
	if testing.Short() {
		t.Skip("end-to-end: skipped with -short")
	}
	for _, bin := range []string{"tmux", "git"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
	exe := filepath.Join(t.TempDir(), "hostd")
	cmd := exec.Command("go", "build", "-o", exe, "../cmd/hostd")
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build hostd: %v\n%s", err, out)
	}
	return exe
}

// TestEndToEndWorkflow covers: auth, task lifecycle in tmux, approval delivery and
// duplicate/mismatch rejection, command validation and confirmation, WebSocket
// replay and reconnect without duplicates, two concurrent tasks with worktree
// isolation, daemon restart with session re-attachment, lost-session detection,
// cancellation, host status and the server-side dashboard image (drawn in Go,
// not the web app; the browser suite in tests/browser drives the web app).
func TestEndToEndWorkflow(t *testing.T) {
	exe := buildHostd(t)
	report := filepath.Join(t.TempDir(), "report.json")
	cmd := exec.Command(exe, "--self-test", report)
	out, err := cmd.CombinedOutput()
	raw, rerr := os.ReadFile(report)
	if rerr != nil {
		t.Fatalf("no report (%v): %s", err, out)
	}
	var rep selftest.Report
	if err := json.Unmarshal(raw, &rep); err != nil {
		t.Fatal(err)
	}
	for _, s := range rep.Steps {
		if !s.Passed {
			t.Errorf("step %s failed: %s", s.Step, s.Detail)
		} else {
			t.Logf("✓ %s: %s", s.Step, s.Detail)
		}
	}
	if err != nil && !t.Failed() {
		t.Fatalf("hostd exited with %v", err)
	}
}

// TestScreenshotRendersPNG checks hostd draws its server-side dashboard image; it does
// not load the web app.
func TestScreenshotRendersPNG(t *testing.T) {
	exe := buildHostd(t)
	png := filepath.Join(t.TempDir(), "shot.png")
	if out, err := exec.Command(exe, "--screenshot", png).CombinedOutput(); err != nil {
		t.Fatalf("screenshot: %v %s", err, out)
	}
	fi, err := os.Stat(png)
	if err != nil || fi.Size() < 10_000 {
		t.Fatalf("screenshot missing or too small: %v", err)
	}
}
