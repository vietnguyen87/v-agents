package notification

import (
	"context"
	"log/slog"

	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/storage"
)

// Alerts is the one loop that turns attention events into outbound alerts: Web Push to
// the user's phones first, the Teams webhook only when push reached no device (push
// off, no subscription, or every send failed), so a broken push never loses an alert.
// Either destination may be nil.
type Alerts struct {
	bus   *event.Bus
	title func(taskID string) string
	opt   PushOptions // Teams options; push has its own excerpt switch
	push  *WebPush
	hook  *Webhook
	log   *slog.Logger
	// cursor is the newest event already handled; fixed at construction so events
	// published before Run starts (restart recovery) are still delivered.
	cursor int64
}

// NewAlerts returns a loop that starts after the events already stored. title resolves a
// task id to its title; it may return "".
func NewAlerts(bus *event.Bus, title func(string) string, opt PushOptions, push *WebPush, hook *Webhook, log *slog.Logger) *Alerts {
	return &Alerts{bus: bus, title: title, opt: opt, push: push, hook: hook, log: log, cursor: bus.LatestSeq()}
}

// Run delivers events until ctx is cancelled. A live subscription that falls behind
// (slow endpoint) is replaced and the gap is replayed from the database by cursor.
// Events are handled one at a time, in order.
func (a *Alerts) Run(ctx context.Context) {
	for ctx.Err() == nil {
		sub := a.bus.Subscribe()
		a.replay(ctx)
		a.pump(ctx, sub)
		a.bus.Unsubscribe(sub)
	}
}

func (a *Alerts) replay(ctx context.Context) {
	const page = 1000
	for ctx.Err() == nil {
		missed, err := a.bus.List(event.Query{SinceSeq: a.cursor, Types: pushTypes, Limit: page})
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

func (a *Alerts) handle(ctx context.Context, ev storage.Event) {
	if ev.Seq <= a.cursor {
		return
	}
	a.cursor = ev.Seq
	title := ""
	if ev.TaskID != "" && a.title != nil {
		title = a.title(ev.TaskID)
	}
	// Compose the excerpt when either destination may carry it; each strips it otherwise.
	opt := a.opt
	opt.IncludeExcerpt = a.opt.IncludeExcerpt || (a.push != nil && a.push.includeExcerpt)
	p, ok := Compose(ev, title, opt)
	if !ok {
		return
	}
	if a.push != nil && a.push.Deliver(ctx, p) > 0 {
		return
	}
	if a.hook == nil {
		if a.push != nil && ctx.Err() == nil {
			a.log.Warn("alerts: push reached no device and no webhook is set", "event", ev.Type, "seq", ev.Seq)
		}
		return
	}
	if !a.opt.IncludeExcerpt {
		p.Excerpt = ""
	}
	if err := a.hook.Send(ctx, p); err != nil {
		a.log.Warn("push webhook: delivery dropped", "event", ev.Type, "seq", ev.Seq, "err", err)
	}
}
