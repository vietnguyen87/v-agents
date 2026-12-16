package notification

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

// Alerts is the one loop that turns attention events into outbound alerts. Senders are
// tried in order and the first one that reaches a device ends the alert: Web Push to the
// user's phones first, the Teams webhook only when push reached no device (push off, no
// subscription, or every send failed), so a broken push never loses an alert.
type Alerts struct {
	src     EventSource
	title   func(taskID string) string
	opt     PushOptions
	senders []Sender
	log     *slog.Logger
	// cursor is the newest event already handled; fixed at construction so events
	// published before Run starts (restart recovery) are still delivered.
	cursor int64
}

// NewAlerts returns a loop that starts after the events already stored. title resolves a
// task id to its title; it may be nil or return "". opt.AppURL makes alerts link to the
// Inbox. opt.IncludeExcerpt must be true only when at least one sender may carry the
// agent's reply: without it no sender ever receives the excerpt, whatever it does.
func NewAlerts(src EventSource, title func(string) string, opt PushOptions, senders []Sender, log *slog.Logger) *Alerts {
	return &Alerts{src: src, title: title, opt: opt, senders: senders, log: log,
		cursor: src.LatestSeq(context.Background())}
}

// Run delivers events until ctx is cancelled. A live subscription that falls behind
// (slow endpoint) is replaced and the gap is replayed from the database by cursor.
// Events are handled one at a time, in order.
func (a *Alerts) Run(ctx context.Context) {
	for ctx.Err() == nil {
		sub := a.src.Subscribe()
		a.replay(ctx)
		a.pump(ctx, sub)
		a.src.Unsubscribe(sub)
	}
}

func (a *Alerts) replay(ctx context.Context) {
	const page = 1000
	for ctx.Err() == nil {
		missed, err := a.src.List(ctx, event.Query{SinceSeq: a.cursor, Types: pushTypes, Limit: page})
		if err != nil {
			a.log.Warn("alerts: reading missed events failed", "err", err)
			return
		}
		for _, ev := range missed {
			a.handle(ctx, ev)
		}
		if len(missed) < page {
			return
		}
	}
}

func (a *Alerts) pump(ctx context.Context, sub *event.Subscriber) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-sub.Lagged:
			return
		case ev := <-sub.C:
			a.handle(ctx, ev)
		}
	}
}

func (a *Alerts) handle(ctx context.Context, ev domain.Event) {
	if ev.Seq <= a.cursor {
		return
	}
	a.cursor = ev.Seq
	title := ""
	if ev.TaskID != "" && a.title != nil {
		title = a.title(ev.TaskID)
	}
	// The excerpt is composed only when some sender may carry it; each sender still drops
	// it unless its own setting allows it.
	p, ok := Compose(ev, title, a.opt)
	if !ok {
		return
	}
	failed := false
	for _, s := range a.senders {
		reached, err := s.Send(ctx, p)
		if reached {
			return
		}
		if err != nil && ctx.Err() == nil {
			failed = true
			a.log.Warn("alerts: delivery dropped", "sender", fmt.Sprintf("%T", s), "event", ev.Type, "seq", ev.Seq, "err", err)
		}
	}
	if !failed && ctx.Err() == nil {
		a.log.Warn("alerts: no destination reached a device", "event", ev.Type, "seq", ev.Seq)
	}
}
