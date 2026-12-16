package event

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
)

// memStore is an in-memory Store. memTx rolls it back by restoring a snapshot.
type memStore struct{ events []domain.Event }

func (s *memStore) NextSessionSeq(_ context.Context, sessionID string) (int64, error) {
	var last int64
	for _, e := range s.events {
		if e.SessionID == sessionID {
			last = max(last, e.SessionSeq)
		}
	}
	return last + 1, nil
}

func (s *memStore) Append(_ context.Context, e *domain.Event) error {
	e.Seq = int64(len(s.events)) + 1
	s.events = append(s.events, *e)
	return nil
}

func (s *memStore) Query(_ context.Context, q Query) ([]domain.Event, error) {
	var out []domain.Event
	for _, e := range s.events {
		if e.Seq > q.SinceSeq && (q.TaskID == "" || e.TaskID == q.TaskID) &&
			(q.SessionID == "" || e.SessionID == q.SessionID) && (len(q.Types) == 0 || slices.Contains(q.Types, e.Type)) {
			out = append(out, e)
		}
	}
	return out[:min(len(out), q.Limit)], nil
}

func (s *memStore) LatestSeq(context.Context) (int64, error) { return int64(len(s.events)), nil }

func (s *memStore) DeleteBefore(_ context.Context, cutoff time.Time) error {
	s.events = slices.DeleteFunc(s.events, func(e domain.Event) bool { return e.CreatedAt.Before(cutoff) })
	return nil
}

// memTx is a TxRunner over memStore: a failed transaction restores the events stored
// before it, and after-commit work runs only when the outermost call succeeds.
type memTx struct{ store *memStore }

type memTxKey struct{}

type memTxState struct{ after []func() }

func (m *memTx) WithinTx(ctx context.Context, fn func(context.Context) error) error {
	if _, ok := ctx.Value(memTxKey{}).(*memTxState); ok {
		return fn(ctx)
	}
	st, snap := &memTxState{}, slices.Clone(m.store.events)
	if err := fn(context.WithValue(ctx, memTxKey{}, st)); err != nil {
		m.store.events = snap
		return err
	}
	for _, f := range st.after {
		f()
	}
	return nil
}

func (m *memTx) AfterCommit(ctx context.Context, fn func()) {
	if st, ok := ctx.Value(memTxKey{}).(*memTxState); ok {
		st.after = append(st.after, fn)
		return
	}
	fn()
}

var t0 = time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)

func newBus() (*Bus, *memStore, *memTx) {
	store := &memStore{}
	tx := &memTx{store: store}
	return NewBus(store, tx, func() time.Time { return t0 }, slog.New(slog.NewTextHandler(io.Discard, nil))), store, tx
}

func TestPublishAssignsOrderAndDefaults(t *testing.T) {
	b, _, _ := newBus()
	sub := b.Subscribe()
	defer b.Unsubscribe(sub)
	for range 3 {
		b.Publish(context.Background(), Draft{Type: AgentStarted, Source: "test", SessionID: "s1"})
		b.Publish(context.Background(), Draft{Type: AgentStarted, Source: "test", SessionID: "s2"})
	}
	ev, err := b.Publish(context.Background(), Draft{Type: ToolCompleted, Payload: map[string]any{"k": 1}})
	if err != nil {
		t.Fatal(err)
	}
	if ev.Seq != 7 || ev.Severity != SevInfo || ev.Payload != `{"k":1}` || !ev.CreatedAt.Equal(t0) || ev.SessionSeq != 0 || ev.ID == "" {
		t.Fatalf("stored event %+v", ev)
	}
	all, _ := b.List(context.Background(), Query{})
	perSession := map[string]int64{}
	for _, e := range all[:6] {
		if e.SessionSeq != perSession[e.SessionID]+1 {
			t.Fatalf("session %s seq %d after %d", e.SessionID, e.SessionSeq, perSession[e.SessionID])
		}
		perSession[e.SessionID] = e.SessionSeq
	}
	if all[0].Payload != "{}" {
		t.Errorf("payload without fields = %q, want {}", all[0].Payload)
	}
	if len(sub.C) != 7 {
		t.Fatalf("live subscriber got %d events, want 7", len(sub.C))
	}
}

func TestListClampsLimit(t *testing.T) {
	b, _, _ := newBus()
	for range 205 {
		b.Publish(context.Background(), Draft{Type: ToolCompleted})
	}
	for _, limit := range []int{0, -1, 1001} {
		if got, _ := b.List(context.Background(), Query{Limit: limit}); len(got) != 200 {
			t.Errorf("limit %d returned %d events, want the default 200", limit, len(got))
		}
	}
	if got, _ := b.List(context.Background(), Query{Limit: 5}); len(got) != 5 {
		t.Errorf("limit 5 returned %d", len(got))
	}
}

// A failing projector rolls the event back and nothing is delivered.
func TestProjectorErrorRollsBackEvent(t *testing.T) {
	b, store, _ := newBus()
	boom := errors.New("boom")
	b.AddProjector(func(context.Context, domain.Event) error { return boom })
	sub := b.Subscribe()
	defer b.Unsubscribe(sub)
	if _, err := b.Publish(context.Background(), Draft{Type: AgentFailed}); !errors.Is(err, boom) {
		t.Fatalf("err %v, want the projector's", err)
	}
	if len(store.events) != 0 || len(sub.C) != 0 {
		t.Fatalf("stored %d, delivered %d; want neither", len(store.events), len(sub.C))
	}
}

// Projectors see the stored event (seq assigned) inside the event's transaction.
func TestProjectorSeesStoredEventInTx(t *testing.T) {
	b, _, _ := newBus()
	var got domain.Event
	var inTx bool
	b.AddProjector(func(ctx context.Context, ev domain.Event) error {
		got, inTx = ev, ctx.Value(memTxKey{}) != nil
		return nil
	})
	b.Publish(context.Background(), Draft{Type: AgentCompleted, TaskID: "t"})
	if got.Seq != 1 || got.TaskID != "t" || !inTx {
		t.Fatalf("projector got %+v (in tx %v)", got, inTx)
	}
}

// Inside an outer transaction, delivery waits for its commit and is dropped on rollback.
func TestFanoutWaitsForOuterCommit(t *testing.T) {
	b, store, tx := newBus()
	sub := b.Subscribe()
	defer b.Unsubscribe(sub)
	tx.WithinTx(context.Background(), func(ctx context.Context) error {
		b.Publish(ctx, Draft{Type: AgentCompleted})
		if len(sub.C) != 0 {
			t.Error("event delivered before the outer commit")
		}
		return nil
	})
	if len(sub.C) != 1 {
		t.Fatalf("delivered %d after commit, want 1", len(sub.C))
	}
	<-sub.C

	boom := errors.New("boom")
	tx.WithinTx(context.Background(), func(ctx context.Context) error {
		b.Publish(ctx, Draft{Type: AgentFailed})
		return boom
	})
	if len(sub.C) != 0 || len(store.events) != 1 {
		t.Fatalf("after rollback: delivered %d, stored %d; want 0 and 1", len(sub.C), len(store.events))
	}
}

func TestSlowSubscriberIsMarkedLagged(t *testing.T) {
	b, _, _ := newBus()
	sub := b.Subscribe()
	for i := 0; i < cap(sub.C)+1; i++ {
		b.Publish(context.Background(), Draft{Type: ToolCompleted, Source: "test"})
	}
	select {
	case <-sub.Lagged:
	default:
		t.Fatal("overflowing subscriber was not marked lagged")
	}
	if b.LatestSeq(context.Background()) != int64(cap(sub.C)+1) {
		t.Fatal("events lost from the store")
	}
	if b.SubscriberCount() != 0 {
		t.Fatal("lagged subscriber still registered")
	}
}

func TestPruneUsesClock(t *testing.T) {
	b, store, _ := newBus()
	store.events = []domain.Event{{Seq: 1, CreatedAt: t0.Add(-49 * time.Hour)}, {Seq: 2, CreatedAt: t0.Add(-47 * time.Hour)}}
	if err := b.Prune(context.Background(), 48*time.Hour); err != nil {
		t.Fatal(err)
	}
	if len(store.events) != 1 || store.events[0].Seq != 2 {
		t.Fatalf("kept %+v, want only the event inside the window", store.events)
	}
}

// drain returns the seqs waiting in sub.C.
func drain(sub *Subscriber) []int64 {
	var out []int64
	for {
		select {
		case e := <-sub.C:
			out = append(out, e.Seq)
		default:
			return out
		}
	}
}

// Commit callbacks can reach delivery out of seq order; subscribers still see seq order.
func TestDeliverHoldsEventsUntilEarlierSeq(t *testing.T) {
	store := &memStore{events: []domain.Event{{Seq: 1}}}
	b := NewBus(store, &memTx{store: store}, func() time.Time { return t0 }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	sub := b.Subscribe()
	defer b.Unsubscribe(sub)
	b.deliver(domain.Event{Seq: 4})
	b.deliver(domain.Event{Seq: 3})
	if got := drain(sub); len(got) != 0 {
		t.Fatalf("delivered %v before seq 2", got)
	}
	b.deliver(domain.Event{Seq: 2})
	b.deliver(domain.Event{Seq: 5})
	if got := drain(sub); !slices.Equal(got, []int64{2, 3, 4, 5}) {
		t.Fatalf("delivered %v, want 2 3 4 5", got)
	}
}

// With no stored event the next seq is unknown (the counter keeps rising past events that
// retention deleted): delivery starts at the first event delivered, without a wait.
func TestDeliverStartsAtTheFirstEventWhenNoneIsStored(t *testing.T) {
	b, _, _ := newBus()
	sub := b.Subscribe()
	defer b.Unsubscribe(sub)
	b.deliver(domain.Event{Seq: 501})
	b.deliver(domain.Event{Seq: 502})
	if got := drain(sub); !slices.Equal(got, []int64{501, 502}) {
		t.Fatalf("delivered %v, want 501 502 at once", got)
	}
}

// A seq whose delivery never comes stalls the stream for holdTimeout only; if it shows up
// later it is still delivered.
func TestDeliverSkipsMissingSeqAfterTimeout(t *testing.T) {
	old := holdTimeout
	holdTimeout = 20 * time.Millisecond
	defer func() { holdTimeout = old }()
	b, _, _ := newBus()
	sub := b.Subscribe()
	defer b.Unsubscribe(sub)
	b.deliver(domain.Event{Seq: 2})
	b.deliver(domain.Event{Seq: 4})
	select {
	case e := <-sub.C:
		if e.Seq != 2 {
			t.Fatalf("first delivered seq %d, want 2", e.Seq)
		}
	case <-time.After(time.Second):
		t.Fatal("held event never delivered")
	}
	select {
	case e := <-sub.C:
		if e.Seq != 4 {
			t.Fatalf("second delivered seq %d, want 4", e.Seq)
		}
	case <-time.After(time.Second):
		t.Fatal("second gap never skipped")
	}
	b.deliver(domain.Event{Seq: 1})
	b.deliver(domain.Event{Seq: 5})
	if got := drain(sub); !slices.Equal(got, []int64{1, 5}) {
		t.Fatalf("after skips delivered %v, want the late 1 then 5", got)
	}
}

// The bus starts delivering after the newest stored event.
func TestNewBusStartsAfterStoredEvents(t *testing.T) {
	store := &memStore{events: []domain.Event{{Seq: 1}, {Seq: 2}}}
	b := NewBus(store, &memTx{store: store}, func() time.Time { return t0 }, slog.New(slog.NewTextHandler(io.Discard, nil)))
	sub := b.Subscribe()
	defer b.Unsubscribe(sub)
	b.deliver(domain.Event{Seq: 4})
	b.deliver(domain.Event{Seq: 3})
	if got := drain(sub); !slices.Equal(got, []int64{3, 4}) {
		t.Fatalf("delivered %v, want 3 4", got)
	}
}
