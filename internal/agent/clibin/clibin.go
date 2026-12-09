// Package clibin checks that an agent CLI is installed by running its --version. It is
// an adapter: the claude and codex providers call it from their Detect methods.
package clibin

import (
	"os/exec"
	"strings"
	"time"
)

// Detect runs `<path> --version` with a short timeout.
func Detect(path string) (bool, string) {
	if path == "" {
		return false, "not configured"
	}
	resolved, err := exec.LookPath(path)
	if err != nil {
		return false, "not installed (" + path + " not found on PATH)"
	}
	cmd := exec.Command(resolved, "--version")
	done := make(chan struct{})
	var out []byte
	go func() { out, _ = cmd.CombinedOutput(); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = cmd.Process.Kill()
		return true, "installed (version check timed out)"
	}
	v := strings.TrimSpace(strings.SplitN(string(out), "\n", 2)[0])
	if v == "" {
		v = "installed"
	}
	return true, v
}
