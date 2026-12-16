package sqlite

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
	"github.com/vietnguyen87/v-agents/internal/notification"
)

var _ event.Store = (*EventStore)(nil)

func quietLog() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }

// newBusAndInbox wires a bus with the Inbox projector on a fresh database, as app does.
func newBusAndInbox(t *testing.T) (*gorm.DB, *event.Bus, *notification.Inbox) {
	t.Helper()
	db, _ := openTx(t)
	bus := event.NewBus(NewEventStore(db), NewTxRunner(db), domain.SystemClock, quietLog())
	inbox := notification.NewInbox(NewNotificationRepo(db), domain.SystemClock, quietLog())
	bus.AddProjector(inbox.Project)
	return db, bus, inbox
}

func TestEventStoreOrderingAndReplay(t *testing.T) {
	_, b, _ := newBusAndInbox(t)
	ctx := context.Background()
	sub := b.Subscribe()
	defer b.Unsubscribe(sub)
	for range 3 {
		b.Publish(ctx, event.Draft{Type: event.AgentStarted, Source: "test", SessionID: "s1"})
		b.Publish(ctx, event.Draft{Type: event.AgentStarted, Source: "test", SessionID: "s2"})
	}
	all, err := b.List(ctx, event.Query{})
	if err != nil || len(all) != 6 {
		t.Fatalf("stored %d events (%v), want 6", len(all), err)
	}
	ids := map[string]bool{}
	perSession := map[string]int64{}
	for i, e := range all {
		if i > 0 && e.Seq <= all[i-1].Seq {
			t.Fatal("seq not increasing")
		}
		if ids[e.ID] {
			t.Fatal("duplicate event id")
		}
		ids[e.ID] = true
		if e.SessionSeq != perSession[e.SessionID]+1 {
			t.Fatalf("session %s seq %d after %d", e.SessionID, e.SessionSeq, perSession[e.SessionID])
		}
		perSession[e.SessionID] = e.SessionSeq
	}
	missed, _ := b.List(ctx, event.Query{SinceSeq: all[3].Seq})
	if len(missed) != 2 || missed[0].Seq != all[4].Seq {
		t.Fatalf("replay after cursor returned %d events", len(missed))
	}
	if len(sub.C) != 6 || b.LatestSeq(ctx) != all[5].Seq {
		t.Fatalf("live subscriber got %d events, latest seq %d", len(sub.C), b.LatestSeq(ctx))
	}
	byType, _ := b.List(ctx, event.Query{SessionID: "s2", Types: []string{event.AgentStarted}, Limit: 2})
	if len(byType) != 2 || byType[0].SessionID != "s2" {
		t.Fatalf("filtered list = %+v", byType)
	}
	// Latest keeps the newest matches, still oldest first.
	newest, _ := b.List(ctx, event.Query{Limit: 2, Latest: true})
	if len(newest) != 2 || newest[0].Seq != all[4].Seq || newest[1].Seq != all[5].Seq {
		t.Fatalf("latest 2 = %+v, want seq %d and %d", newest, all[4].Seq, all[5].Seq)
	}
}

// The event, its Inbox entry and anything else written in the same transaction commit or
// roll back together, and nothing is delivered on rollback.
func TestPublishInsideTxIsAtomicWithInbox(t *testing.T) {
	db, b, _ := newBusAndInbox(t)
	tx := NewTxRunner(db)
	sub := b.Subscribe()
	defer b.Unsubscribe(sub)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	boom := errors.New("boom")
	err := tx.WithinTx(ctx, func(ctx context.Context) error {
		if _, err := b.Publish(ctx, event.Draft{Type: event.AgentFailed, TaskID: "t1"}); err != nil {
			return err
		}
		if err := setting(ctx, db, "with-event"); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err %v", err)
	}
	if n := count(t, db, &eventRow{}) + count(t, db, &notificationRow{}) + settings(t, db); n != 0 || len(sub.C) != 0 {
		t.Fatalf("rows left %d, delivered %d; want 0 and 0", n, len(sub.C))
	}

	if err := tx.WithinTx(ctx, func(ctx context.Context) error {
		_, err := b.Publish(ctx, event.Draft{Type: event.AgentFailed, TaskID: "t1"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if count(t, db, &eventRow{}) != 1 || count(t, db, &notificationRow{}) != 1 || len(sub.C) != 1 {
		t.Fatal("committed event, its Inbox entry or its delivery is missing")
	}
}

// A projector failure rolls back the event row too.
func TestProjectorErrorRollsBackStoredEvent(t *testing.T) {
	db, b, _ := newBusAndInbox(t)
	b.AddProjector(func(context.Context, domain.Event) error { return errors.New("boom") })
	if _, err := b.Publish(context.Background(), event.Draft{Type: event.AgentFailed, TaskID: "t1"}); err == nil {
		t.Fatal("publish succeeded")
	}
	if count(t, db, &eventRow{}) != 0 || count(t, db, &notificationRow{}) != 0 {
		t.Fatal("rows left after a failed projector")
	}
}

func TestEventStoreDeleteBefore(t *testing.T) {
	db, _ := openTx(t)
	s := NewEventStore(db)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	for i, at := range []time.Time{t0.Add(-time.Hour), t0, t0.Add(time.Hour)} {
		e := domain.Event{ID: string(rune('a' + i)), Type: event.ToolCompleted, Payload: "{}", CreatedAt: at}
		if err := s.Append(ctx, &e); err != nil || e.Seq != int64(i+1) {
			t.Fatalf("append: seq %d, err %v", e.Seq, err)
		}
	}
	if err := s.DeleteBefore(ctx, t0); err != nil || count(t, db, &eventRow{}) != 2 {
		t.Fatalf("err %v, rows %d, want 2", err, count(t, db, &eventRow{}))
	}
}

func count(t *testing.T, db *gorm.DB, model any) int64 {
	t.Helper()
	var n int64
	if err := db.Model(model).Count(&n).Error; err != nil {
		t.Fatal(err)
	}
	return n
}

// Concurrent publishers commit in seq order but run their delivery after the connection is
// free, in any order (here other after-commit work registered first delays some of them);
// a live subscriber still receives every event in seq order.
func TestConcurrentPublishDeliversInSeqOrder(t *testing.T) {
	db, b, _ := newBusAndInbox(t)
	tx := NewTxRunner(db)
	sub := b.Subscribe()
	defer b.Unsubscribe(sub)
	const publishers, each = 8, 25
	var wg sync.WaitGroup
	for range publishers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range each {
				err := tx.WithinTx(context.Background(), func(ctx context.Context) error {
					tx.AfterCommit(ctx, func() { time.Sleep(time.Duration(i%3) * time.Millisecond) })
					_, err := b.Publish(ctx, event.Draft{Type: event.ToolCompleted, Source: "test"})
					return err
				})
				if err != nil {
					t.Error(err)
				}
			}
		}()
	}
	wg.Wait()
	var last int64
	for i := 0; i < publishers*each; i++ {
		select {
		case e := <-sub.C:
			if e.Seq != last+1 {
				t.Fatalf("delivered seq %d after %d", e.Seq, last)
			}
			last = e.Seq
		case <-time.After(2 * time.Second):
			t.Fatalf("got %d of %d events", i, publishers*each)
		}
	}
}
