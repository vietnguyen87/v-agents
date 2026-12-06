package power

import (
	"context"
	"io"
	"log/slog"
	"sync/atomic"
	"testing"
	"time"
)

// newTestKeeper runs `sleep` in place of caffeinate so the test works on any OS.
func newTestKeeper() *Keeper {
	return &Keeper{argv: []string{"sleep", "60"}, log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

func TestSetHoldsOneProcessAndReleasesIt(t *testing.T) {
	k := newTestKeeper()
	k.Set(true)
	if !k.Active() {
		t.Fatal("not active after Set(true)")
	}
	first := k.cmd
	k.Set(true)
	if k.cmd != first {
		t.Fatal("a second Set(true) started another process")
	}
	k.Set(false)
	if k.Active() {
		t.Fatal("still active after Set(false)")
	}
	done := make(chan struct{})
	go func() { first.Process.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("keep-awake process was not stopped")
	}
}

func TestRunFollowsActiveTasksAndReleasesOnShutdown(t *testing.T) {
	k := newTestKeeper()
	var n atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { k.Run(ctx, func() int { return int(n.Load()) }, 10*time.Millisecond); close(stopped) }()

	waitFor := func(want bool) {
		t.Helper()
		for i := 0; i < 200 && k.Active() != want; i++ {
			time.Sleep(5 * time.Millisecond)
		}
		if k.Active() != want {
			t.Fatalf("active = %v, want %v", k.Active(), want)
		}
	}
	waitFor(false)
	n.Store(2)
	waitFor(true)
	n.Store(0)
	waitFor(false)
	n.Store(1)
	waitFor(true)
	cancel()
	<-stopped
	if k.Active() {
		t.Fatal("assertion kept after shutdown")
	}
}
