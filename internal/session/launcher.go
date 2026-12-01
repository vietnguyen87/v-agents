package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
)

// LaunchSpec is written (mode 0600) by the daemon and read once by `hostd run-agent`
// inside the tmux pane. Passing argv through a file avoids any shell quoting of
// prompts or paths.
type LaunchSpec struct {
	Argv     []string          `json:"argv"`
	Env      map[string]string `json:"env"`
	Dir      string            `json:"dir"`
	Headless bool              `json:"headless"`
	LogPath  string            `json:"log_path"` // headless stdout copy (clean JSON lines)
}

// WriteSpec stores a spec privately.
func WriteSpec(path string, s LaunchSpec) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return os.WriteFile(path, raw, 0o600)
}

// RunSpec is the body of `hostd run-agent`: it reads and deletes the spec, runs the
// agent attached to this terminal and returns the agent's exit code.
func RunSpec(path string) int {
	raw, err := os.ReadFile(path)
	if err != nil {
		fmt.Fprintln(os.Stderr, "run-agent:", err)
		return 127
	}
	_ = os.Remove(path) // the spec holds the hook token; keep it only in process memory
	var s LaunchSpec
	if err := json.Unmarshal(raw, &s); err != nil || len(s.Argv) == 0 {
		fmt.Fprintln(os.Stderr, "run-agent: invalid launch spec")
		return 127
	}
	bin, err := exec.LookPath(s.Argv[0])
	if err != nil {
		fmt.Fprintf(os.Stderr, "run-agent: %s not found: %v\n", s.Argv[0], err)
		return 127
	}
	cmd := exec.Command(bin, s.Argv[1:]...)
	cmd.Dir = s.Dir
	cmd.Env = os.Environ()
	for k, v := range s.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stdin = os.Stdin
	cmd.Stderr = os.Stderr
	cmd.Stdout = os.Stdout
	if s.Headless && s.LogPath != "" {
		f, err := os.OpenFile(s.LogPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
		if err == nil {
			defer f.Close()
			cmd.Stdout = io.MultiWriter(os.Stdout, f)
		}
	}
	// Forward interrupts (Ctrl+C sent via tmux) to the agent instead of dying first.
	sigs := make(chan os.Signal, 4)
	signal.Notify(sigs, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "run-agent:", err)
		return 127
	}
	go func() {
		for sig := range sigs {
			_ = cmd.Process.Signal(sig)
		}
	}()
	err = cmd.Wait()
	code := 0
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
		if code < 0 {
			code = 130
		}
	} else if err != nil {
		code = 1
	}
	fmt.Printf("\n[agent exited with code %d]\n", code)
	return code
}
