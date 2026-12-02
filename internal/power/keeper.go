// Package power keeps the computer awake while agents work, so idle sleep does not pause
// a running task or cut the phone off from the daemon. On macOS it holds a `caffeinate`
// assertion; on other systems it does nothing.
package power

import (
	"context"
	"log/slog"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"sync"
	"time"
)

// Supported reports whether this OS has a keep-awake mechanism hostd can use.
func Supported() bool { return runtime.GOOS == "darwin" }

// Keeper holds or releases one keep-awake process.
type Keeper struct {
	argv []string
	log  *slog.Logger

	mu  sync.Mutex
	cmd *exec.Cmd
}

// NewKeeper returns a keeper using macOS caffeinate: -i prevents idle sleep, -s prevents
// system sleep on AC power, and -w ends the assertion if hostd itself dies.
// Closing the lid of a laptop without an external display still sleeps the machine.
func NewKeeper(log *slog.Logger) *Keeper {
	return &Keeper{argv: []string{"caffeinate", "-i", "-s", "-w", strconv.Itoa(os.Getpid())}, log: log}
}

// Active reports whether the keep-awake process is running.
func (k *Keeper) Active() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.cmd != nil
}

// Set holds (on) or releases (off) the keep-awake process; repeated calls are no-ops.
func (k *Keeper) Set(on bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	switch {
	case on && k.cmd == nil:
		cmd := exec.Command(k.argv[0], k.argv[1:]...)
		if err := cmd.Start(); err != nil {
			k.log.Warn("keep-awake unavailable", "err", err)
			return
		}
		k.cmd = cmd
		go k.reap(cmd)
		k.log.Info("keeping the computer awake while tasks are active")
	case !on && k.cmd != nil:
		k.cmd.Process.Kill()
		k.cmd = nil
		k.log.Info("no active tasks: the computer may sleep again")
	}
}

// reap waits for cmd and forgets it if it exited on its own (the next Set restarts it).
func (k *Keeper) reap(cmd *exec.Cmd) {
	cmd.Wait()
	k.mu.Lock()
	if k.cmd == cmd {
		k.cmd = nil
	}
	k.mu.Unlock()
}

// Run holds the assertion while active() > 0, checking every interval, and releases it
// when ctx ends.
func (k *Keeper) Run(ctx context.Context, active func() int, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		k.Set(active() > 0)
		select {
		case <-ctx.Done():
			k.Set(false)
			return
		case <-t.C:
		}
	}
}
