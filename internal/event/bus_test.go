package event

import (
	"io"
	"log/slog"
	"path/filepath"
	"testing"

	"personal-ai-workspace/internal/storage/sqlite"
)

func newBus(t *testing.T) *Bus {
	db, err := sqlite.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	return NewBus(db, slog.New(slog.NewTextHandler(io.Discard, nil)))
}

func TestPersistenceOrderingAndReplay(t *testing.T) {
	b := newBus(t)
	sub := b.Subscribe()
	defer b.Unsubscribe(sub)
	for i := 0; i < 3; i++ {
		b.Publish(Event{Type: AgentStarted, Source: "test", SessionID: "s1"})
		b.Publish(Event{Type: AgentStarted, Source: "test", SessionID: "s2"})
	}
	all, err := b.List(Query{})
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
	missed, _ := b.List(Query{SinceSeq: all[3].Seq})
	if len(missed) != 2 || missed[0].Seq != all[4].Seq {
		t.Fatalf("replay after cursor returned %d events", len(missed))
	}
	if len(sub.C) != 6 {
		t.Fatalf("live subscriber got %d events, want 6", len(sub.C))
	}
}

func TestSlowSubscriberIsMarkedLagged(t *testing.T) {
	b := newBus(t)
	sub := b.Subscribe()
	for i := 0; i < cap(sub.C)+1; i++ {
		b.Publish(Event{Type: ToolCompleted, Source: "test"})
	}
	select {
	case <-sub.Lagged:
	default:
		t.Fatal("overflowing subscriber was not marked lagged")
	}
	if b.LatestSeq() != int64(cap(sub.C)+1) {
		t.Fatal("events lost from the store")
	}
}
