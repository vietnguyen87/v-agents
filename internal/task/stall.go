package task

import (
	"context"
	"crypto/sha256"
	"fmt"
	"time"

	"github.com/vietnguyen87/v-agents/internal/agent"
	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

// stallWatch is what the monitor remembers about a quiet session between polls. Only a
// hash of the visible screen is kept: the screen text is never stored or sent.
type stallWatch struct {
	screen    [sha256.Size]byte // visible screen at the previous poll
	changedAt time.Time         // when the screen was last seen to change; zero: not since the watch began
	alerted   bool              // the alert for this quiet spell was published
}

// watchStall alerts once when an interactive RUNNING task has gone quiet: no hook for
// Options.StallAfter (counted from hostd's start at the earliest, so a task that was active
// just before a restart is given the whole time again) and the same visible screen at two
// captures one poll apart. A rate limit, an expired login or a provider error can stop an
// agent like that without any hook. The alert does not change the task's state.
//
// A new hook (it moves LastActivityAt, which drops the watch) or a changed screen arms the
// alert again; after a changed screen the screen must then stay the same for StallAfter
// before the next alert.
func (mon *Monitor) watchStall(ctx context.Context, taskID string) {
	if mon.opt.StallAfter <= 0 {
		return
	}
	t, err := mon.Get(ctx, taskID)
	if err != nil || t.SessionID == "" {
		return
	}
	now := mon.d.Now()
	quietSince := t.LastActivityAt
	if mon.startedAt.After(quietSince) {
		quietSince = mon.startedAt
	}
	if t.Status != domain.StatusRunning || t.Mode != agent.ModeInteractive || now.Sub(quietSince) < mon.opt.StallAfter {
		mon.stalls.Delete(t.SessionID) // not quiet, or not a task this alert is for: start over later
		return
	}
	s, err := mon.Session(ctx, t.SessionID)
	if err != nil {
		return
	}
	screen, err := mon.d.Runner.Capture(s.TmuxSession, 0, false)
	if err != nil {
		return
	}
	sum := sha256.Sum256([]byte(screen))
	v, seen := mon.stalls.Load(t.SessionID)
	if !seen {
		mon.stalls.Store(t.SessionID, stallWatch{screen: sum}) // compared at the next poll
		return
	}
	w := v.(stallWatch)
	switch {
	case w.screen != sum:
		mon.stalls.Store(t.SessionID, stallWatch{screen: sum, changedAt: now})
		return
	case w.alerted || (!w.changedAt.IsZero() && now.Sub(w.changedAt) < mon.opt.StallAfter):
		return
	}
	if mon.publishStall(ctx, t) {
		w.alerted = true
		mon.stalls.Store(t.SessionID, w)
	}
}

// publishStall publishes the alert if the task is still running in the same session, and
// reports whether it was stored (a failed write is tried again at the next poll).
func (mon *Monitor) publishStall(ctx context.Context, t domain.Task) bool {
	mon.mu.Lock() // a hook moving the task meanwhile wins: no alert for a task that moved on
	defer mon.mu.Unlock()
	cur, err := mon.Get(ctx, t.ID)
	if err != nil || cur.Status != domain.StatusRunning || cur.SessionID != t.SessionID {
		return false
	}
	minutes := int(mon.opt.StallAfter / time.Minute)
	_, err = mon.d.Events.Publish(ctx, event.Draft{Type: event.AgentStalled, Source: "session-manager", Severity: event.SevWarning,
		TaskID: t.ID, SessionID: t.SessionID, Message: fmt.Sprintf("%s: No activity for %d min", cur.Title, minutes),
		Payload: map[string]any{"quiet_minutes": minutes}})
	return err == nil
}
