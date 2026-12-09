package selftest

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"syscall"
)

// ServeInfo is the one JSON line `hostd --sandbox-serve` prints once the sandbox is
// healthy, so a test runner (the browser suite) can find the daemon and its token.
type ServeInfo struct {
	URL   string `json:"url"`
	Token string `json:"token"`
	Repo  string `json:"repo"`
}

// Serve starts the same sandbox as the self-test (temp data dir, private tmux server,
// temp git repository, mock agent as the default provider), prints a ServeInfo line to
// stdout and keeps it running until SIGINT, SIGTERM or SIGHUP, then removes it. If the
// daemon stops on its own, Serve removes the sandbox and returns its error. It seeds
// nothing: callers create the tasks they need through the API.
func Serve(exe, version string, web fs.FS) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	sb, err := NewSandbox(exe, version, web)
	if err != nil {
		return err
	}
	defer sb.Close()
	enc := json.NewEncoder(os.Stdout)
	enc.SetEscapeHTML(false) // the line is read by a regular expression, not an HTML page
	if err := enc.Encode(ServeInfo{URL: sb.Base, Token: sb.Token, Repo: sb.Repo}); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return nil
	case err := <-sb.done:
		sb.cancel() // already stopped: Close must not wait on done again
		sb.cancel = nil
		return fmt.Errorf("sandbox daemon stopped: %v", err)
	}
}
