package session

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// newTestTmux starts an isolated tmux server (own -L socket) with one session
// running a long sleep, and kills the server when the test ends.
func newTestTmux(t *testing.T) (*Tmux, string) {
	t.Helper()
	tm := &Tmux{Path: "tmux", Socket: fmt.Sprintf("pa-test-%d", os.Getpid()), Width: 120, Height: 40, HistoryLimit: 1000}
	if ok, _ := tm.Available(); !ok {
		t.Skip("tmux not installed")
	}
	t.Cleanup(func() { _, _ = tm.run("kill-server") })
	const name = "resize-test"
	if err := tm.Start(name, t.TempDir(), []string{"sleep", "600"}); err != nil {
		t.Fatalf("start session: %v", err)
	}
	return tm, name
}

func windowSize(t *testing.T, tm *Tmux, name string) (size, mode string) {
	t.Helper()
	out, err := tm.run("display-message", "-p", "-t", name+":", "#{window_width}x#{window_height}|#{window-size}")
	if err != nil {
		t.Fatalf("read window size: %v", err)
	}
	size, mode, _ = strings.Cut(strings.TrimSpace(out), "|")
	return size, mode
}

func TestResizeWithoutClientAppliesSizeAndUnpinsWindow(t *testing.T) {
	tm, name := newTestTmux(t)
	if err := tm.Resize(name, 60, 20); err != nil {
		t.Fatalf("resize: %v", err)
	}
	size, mode := windowSize(t, tm, name)
	if size != "60x20" {
		t.Errorf("window size = %s, want 60x20", size)
	}
	// "manual" would pin a laptop or SSH client that attaches later to 60x20.
	if mode != "latest" {
		t.Errorf("window-size = %q, want latest", mode)
	}
}

func TestResizeRefusedWhileClientAttached(t *testing.T) {
	tm, name := newTestTmux(t)
	// A control-mode client counts as attached, like a laptop or SSH terminal.
	client := exec.Command(tm.Path, "-L", tm.socket(), "-C", "attach", "-t", name)
	stdin, err := client.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	client.Stdout = io.Discard
	if err := client.Start(); err != nil {
		t.Fatalf("attach client: %v", err)
	}
	t.Cleanup(func() { _ = stdin.Close(); _ = client.Wait() })

	deadline := time.Now().Add(3 * time.Second)
	for {
		st, err := tm.State(name)
		if err != nil {
			t.Fatal(err)
		}
		if st.Attached > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("client never attached")
		}
		time.Sleep(50 * time.Millisecond)
	}

	before, _ := windowSize(t, tm, name)
	if err := tm.Resize(name, 60, 20); !errors.Is(err, ErrClientAttached) {
		t.Fatalf("resize error = %v, want ErrClientAttached", err)
	}
	if after, _ := windowSize(t, tm, name); after != before {
		t.Errorf("window size changed from %s to %s while a client was attached", before, after)
	}
}

func TestResizeMissingSession(t *testing.T) {
	tm, _ := newTestTmux(t)
	if err := tm.Resize("no-such-session", 60, 20); !errors.Is(err, ErrNoSession) {
		t.Fatalf("resize error = %v, want ErrNoSession", err)
	}
}
