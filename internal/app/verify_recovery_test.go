package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/config"
	"github.com/vietnguyen87/v-agents/internal/storage/sqlite"
)

// A hostd that cannot bind its port (another one is running) leaves verify runs alone; one
// that binds settles the run an earlier hostd left and stores it as interrupted.
func TestVerifyRunsAreSettledOnlyByTheHostdHoldingThePort(t *testing.T) {
	busy, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := busy.Addr().(*net.TCPAddr).Port
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	os.WriteFile(cfgPath, []byte(fmt.Sprintf("server: {port: %d}\nstorage: {data_dir: %s}\n", port, dir)), 0o600)
	cfg, err := config.Load(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(cfg.TasksDir(), "t1", "verify.json")
	os.MkdirAll(filepath.Dir(marker), 0o700)
	if err := os.WriteFile(marker, []byte(`{"run_id":"r1","task_id":"t1","kind":"test","check":"make test","started_at":"2026-01-02T03:04:05Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()

	if err := a.Serve(context.Background()); err == nil || !strings.Contains(err.Error(), "cannot listen") {
		t.Fatalf("serve on a busy port: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("a hostd without its port settled the run: %v", err)
	}
	rows, _ := sqlite.NewCheckRunRepo(a.DB).Recent(context.Background(), "t1", 10)
	if len(rows) != 0 {
		t.Fatalf("stored %+v", rows)
	}

	busy.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- a.Serve(ctx) }()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(marker); os.IsNotExist(err) {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	rows, _ = sqlite.NewCheckRunRepo(a.DB).Recent(context.Background(), "t1", 10)
	if len(rows) != 1 || rows[0].Source != "hostd" || rows[0].Result != "interrupted" {
		t.Fatalf("rows %+v", rows)
	}
}
