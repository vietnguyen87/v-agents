package resource

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

type memMetrics struct {
	mu      sync.Mutex
	rows    []domain.HostMetric
	cutoffs []time.Time
	err     error
}

func (m *memMetrics) Insert(_ context.Context, h domain.HostMetric) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.err != nil {
		return m.err
	}
	h.ID = int64(len(m.rows) + 1)
	m.rows = append(m.rows, h)
	return nil
}

// Recent returns newest first, like the table ordered by id DESC.
func (m *memMetrics) Recent(_ context.Context, since time.Time, limit int) ([]domain.HostMetric, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []domain.HostMetric
	for i := len(m.rows) - 1; i >= 0 && len(out) < limit; i-- {
		if !m.rows[i].CreatedAt.Before(since) {
			out = append(out, m.rows[i])
		}
	}
	return out, m.err
}

func (m *memMetrics) DeleteBefore(_ context.Context, cutoff time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cutoffs = append(m.cutoffs, cutoff)
	return m.err
}

type fixedSampler struct{ s SystemStats }

func (f *fixedSampler) Sample(string) SystemStats { return f.s }

type recEvents struct{ drafts []event.Draft }

func (r *recEvents) Publish(_ context.Context, d event.Draft) (domain.Event, error) {
	r.drafts = append(r.drafts, d)
	return domain.Event{}, nil
}

type counts struct{ sessions, running int }

func (c counts) ActiveSessionCount() int { return c.sessions }
func (c counts) RunningTaskCount() int   { return c.running }

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

type fixture struct {
	m       *Monitor
	repo    *memMetrics
	sampler *fixedSampler
	events  *recEvents
	clock   *clock
}

func newFixture(th Thresholds) fixture {
	f := fixture{repo: &memMetrics{}, sampler: &fixedSampler{}, events: &recEvents{},
		clock: &clock{t: time.Date(2026, 12, 9, 8, 0, 0, 0, time.UTC)}}
	f.m = NewMonitor(f.repo, f.sampler, f.events, f.clock.now, nil, "/data", th, time.Second, 10*time.Minute, 24*time.Hour)
	return f
}

// A sample rounds percentages to one decimal, carries the counts and thresholds, is
// stored, and becomes the heartbeat.
func TestSampleStoresAndRounds(t *testing.T) {
	f := newFixture(Thresholds{CPU: 90})
	f.sampler.s = SystemStats{Hostname: "mac", CPUPercent: 12.345, MemPercent: 50.06, MemUsedBytes: 1, MemTotalBytes: 2,
		DiskPercent: 70.04, DiskUsedBytes: 3, DiskTotalBytes: 4, Load1: 1.5}
	f.m.SetCounter(counts{sessions: 2, running: 1})
	s := f.m.Sample(context.Background())
	if s.Hostname != "mac" || s.CPUPercent != 12.3 || s.MemPercent != 50.1 || s.DiskPercent != 70 || s.Load1 != 1.5 {
		t.Errorf("snapshot = %+v", s)
	}
	if s.MemUsedBytes != 1 || s.MemTotalBytes != 2 || s.DiskUsedBytes != 3 || s.DiskTotalBytes != 4 || s.DiskPath != "/data" {
		t.Errorf("byte counts or disk path = %+v", s)
	}
	if s.ActiveSessions != 2 || s.RunningTasks != 1 || s.Thresholds.CPU != 90 || !s.SampledAt.Equal(f.clock.t) || len(s.Exceeded) != 0 {
		t.Errorf("counts, thresholds or time = %+v", s)
	}
	want := domain.HostMetric{ID: 1, CPUPercent: 12.3, MemPercent: 50.1, DiskPercent: 70, Load1: 1.5, ActiveSessions: 2,
		RunningTasks: 1, CreatedAt: f.clock.t}
	if len(f.repo.rows) != 1 || f.repo.rows[0] != want {
		t.Errorf("stored %+v, want %+v", f.repo.rows, want)
	}
	if got := f.m.Last(); got.CPUPercent != 12.3 {
		t.Errorf("Last = %+v", got)
	}
}

// A failed write does not lose the heartbeat.
func TestSampleKeepsHeartbeatWhenStoringFails(t *testing.T) {
	f := newFixture(Thresholds{})
	f.repo.err = errors.New("disk full")
	f.sampler.s.CPUPercent = 5
	f.m.Sample(context.Background())
	if f.m.Last().CPUPercent != 5 {
		t.Fatal("heartbeat not updated")
	}
}

// A metric at or above its threshold is reported every sample but alerted once per
// cooldown; zero disables a check; 98% and above is critical.
func TestThresholdsAndCooldown(t *testing.T) {
	f := newFixture(Thresholds{CPU: 80, Memory: 0, Disk: 90})
	f.sampler.s = SystemStats{CPUPercent: 80, MemPercent: 100, DiskPercent: 98}
	ctx := context.Background()
	s := f.m.Sample(ctx)
	if len(s.Exceeded) != 2 || s.Exceeded[0] != "cpu" || s.Exceeded[1] != "disk" {
		t.Fatalf("exceeded = %v, want [cpu disk] (memory check disabled)", s.Exceeded)
	}
	if len(f.events.drafts) != 2 {
		t.Fatalf("alerts = %d, want 2", len(f.events.drafts))
	}
	cpu, disk := f.events.drafts[0], f.events.drafts[1]
	if cpu.Type != event.HostThreshold || cpu.Severity != event.SevWarning || cpu.Source != "resource-monitor" {
		t.Errorf("cpu alert = %+v", cpu)
	}
	if cpu.Message != "cpu usage 80.0% is above the 80% threshold" || cpu.Payload["metric"] != "cpu" {
		t.Errorf("cpu alert text/payload = %q %v", cpu.Message, cpu.Payload)
	}
	if disk.Severity != event.SevCritical {
		t.Errorf("disk at 98%% severity = %s, want critical", disk.Severity)
	}

	f.clock.t = f.clock.t.Add(9 * time.Minute)
	if s := f.m.Sample(ctx); len(s.Exceeded) != 2 || len(f.events.drafts) != 2 {
		t.Fatalf("within the cooldown: exceeded %v, alerts %d; want still exceeded, no new alert", s.Exceeded, len(f.events.drafts))
	}
	f.clock.t = f.clock.t.Add(time.Minute)
	f.m.Sample(ctx)
	if len(f.events.drafts) != 4 {
		t.Fatalf("after the cooldown: alerts %d, want 4", len(f.events.drafts))
	}
	f.sampler.s = SystemStats{CPUPercent: 79.9}
	if s := f.m.Sample(ctx); len(s.Exceeded) != 0 {
		t.Fatalf("below threshold: exceeded %v", s.Exceeded)
	}
}

func TestNoEventsMeansNoAlerts(t *testing.T) {
	m := NewMonitor(&memMetrics{}, &fixedSampler{SystemStats{CPUPercent: 99}}, nil, time.Now, nil, "/", Thresholds{CPU: 50},
		time.Second, time.Minute, time.Hour)
	if s := m.Sample(context.Background()); len(s.Exceeded) != 1 {
		t.Fatalf("exceeded = %v", s.Exceeded)
	}
}

func TestSetThresholdsValidates(t *testing.T) {
	f := newFixture(Thresholds{})
	for _, bad := range []Thresholds{{CPU: -1}, {Memory: 101}, {Disk: 100.5}} {
		if err := f.m.SetThresholds(bad); err == nil {
			t.Errorf("%+v accepted", bad)
		}
	}
	if err := f.m.SetThresholds(Thresholds{CPU: 100, Memory: 0, Disk: 50}); err != nil {
		t.Fatal(err)
	}
	if s := f.m.Sample(context.Background()); s.Thresholds.Disk != 50 {
		t.Fatalf("new thresholds not used: %+v", s.Thresholds)
	}
}

// History is oldest first and its limit defaults to 240 and is capped at 2000.
func TestHistoryOrderAndLimit(t *testing.T) {
	f := newFixture(Thresholds{})
	ctx := context.Background()
	start := f.clock.t
	for i := 0; i < 300; i++ {
		f.sampler.s.CPUPercent = float64(i % 100)
		f.m.Sample(ctx)
		f.clock.t = f.clock.t.Add(time.Second)
	}
	h, err := f.m.History(ctx, start, 3)
	if err != nil || len(h) != 3 || h[0].ID != 298 || h[2].ID != 300 {
		t.Fatalf("History(limit 3) = %+v, %v; want the newest 3, oldest first", h, err)
	}
	for _, limit := range []int{0, -5, 2001} {
		if h, _ := f.m.History(ctx, start, limit); len(h) != 240 {
			t.Errorf("History(limit %d) returned %d, want 240", limit, len(h))
		}
	}
	if h, _ := f.m.History(ctx, start.Add(295*time.Second), 0); len(h) != 5 {
		t.Errorf("since filter: %d samples, want 5", len(h))
	}
}

// Run samples at once and on every tick until ctx ends.
func TestRunSamplesUntilCancelled(t *testing.T) {
	repo := &memMetrics{}
	m := NewMonitor(repo, &fixedSampler{}, nil, time.Now, nil, "/", Thresholds{}, 10*time.Millisecond, time.Minute, time.Hour)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { m.Run(ctx); close(done) }()
	deadline := time.After(2 * time.Second)
	for {
		repo.mu.Lock()
		n := len(repo.rows)
		repo.mu.Unlock()
		if n >= 3 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("only %d samples stored", n)
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return after cancel")
	}
}

// Pruning removes samples older than the retention period.
func TestPruneUsesRetention(t *testing.T) {
	f := newFixture(Thresholds{})
	f.m.prune(context.Background())
	if len(f.repo.cutoffs) != 1 || !f.repo.cutoffs[0].Equal(f.clock.t.Add(-24*time.Hour)) {
		t.Fatalf("cutoffs = %v", f.repo.cutoffs)
	}
}
