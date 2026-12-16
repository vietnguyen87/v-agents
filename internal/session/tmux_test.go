package session

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/terminal"
)

// newTestTmux starts an isolated tmux server (own -L socket) with one session
// running a long sleep, and kills the server when the test ends. Each test gets its
// own socket: a server killed by the previous test may still be exiting, and a new
// client on its socket then fails with "server exited unexpectedly" (seen on Linux CI).
func newTestTmux(t *testing.T) (*Tmux, string) {
	t.Helper()
	socket := fmt.Sprintf("pa-test-%d-%s", os.Getpid(), strings.ReplaceAll(t.Name(), "/", "-"))
	tm := &Tmux{Path: "tmux", Socket: socket, Width: 120, Height: 40, HistoryLimit: 1000}
	if ok, _ := tm.Available(); !ok {
		t.Skip("tmux not installed")
	}
	t.Cleanup(func() {
		_, _ = tm.run("kill-server")
		// kill-server leaves the socket file behind ($TMUX_TMPDIR or /tmp, then tmux-<uid>).
		dir := os.Getenv("TMUX_TMPDIR")
		if dir == "" {
			dir = "/tmp"
		}
		_ = os.Remove(filepath.Join(dir, fmt.Sprintf("tmux-%d", os.Getuid()), socket))
	})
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
	if err := tm.Resize("no-such-session", 60, 20); !errors.Is(err, terminal.ErrNoSession) {
		t.Fatalf("resize error = %v, want terminal.ErrNoSession", err)
	}
}

// A screen captured with colours and passed through the cleaner keeps its rows,
// blank ones included, which is what a closed session's saved screen relies on.
func TestCapturedScreenSurvivesCleaning(t *testing.T) {
	tm, _ := newTestTmux(t)
	const name = "snapshot-test"
	if err := tm.Start(name, t.TempDir(), []string{"sh", "-c", `printf '\033[31mred\033[0m\n\nthird row\n'; sleep 600`}); err != nil {
		t.Fatalf("start: %v", err)
	}
	var screen string
	for i := 0; i < 50 && !strings.Contains(screen, "third row"); i++ {
		time.Sleep(50 * time.Millisecond)
		screen, _ = tm.Capture(name, 100, true)
	}
	if !strings.Contains(screen, "\x1b[31m") {
		t.Fatalf("capture lost colours: %q", screen)
	}
	if got := terminal.CleanTerminalLog(screen, false); !strings.HasPrefix(got, "red\n\nthird row\n") {
		t.Fatalf("plain: %q", got)
	}
	if got := terminal.CleanTerminalLog(screen, true); !strings.Contains(got, "\x1b[31mred") {
		t.Fatalf("ansi: %q", got)
	}
}
