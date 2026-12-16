// Package resource samples host CPU, memory and disk, stores the history and raises
// local notifications when configured thresholds are crossed.
package resource

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"sync"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

// Thresholds in percent. Zero disables a check.
type Thresholds struct {
	CPU    float64 `json:"cpu_percent"`
	Memory float64 `json:"memory_percent"`
	Disk   float64 `json:"disk_percent"`
}

// Snapshot is the latest host status.
type Snapshot struct {
	Hostname       string     `json:"hostname"`
	OS             string     `json:"os"`
	Arch           string     `json:"arch"`
	CPUCores       int        `json:"cpu_cores"`
	CPUPercent     float64    `json:"cpu_percent"`
	MemPercent     float64    `json:"mem_percent"`
	MemUsedBytes   uint64     `json:"mem_used_bytes"`
	MemTotalBytes  uint64     `json:"mem_total_bytes"`
	DiskPercent    float64    `json:"disk_percent"`
	DiskUsedBytes  uint64     `json:"disk_used_bytes"`
	DiskTotalBytes uint64     `json:"disk_total_bytes"`
	DiskPath       string     `json:"disk_path"`
	Load1          float64    `json:"load1"`
	ActiveSessions int        `json:"active_sessions"`
	RunningTasks   int        `json:"running_tasks"`
	SampledAt      time.Time  `json:"sampled_at"`
	Thresholds     Thresholds `json:"thresholds"`
	Exceeded       []string   `json:"exceeded"`
}

type Monitor struct {
	repo      MetricRepository
	sampler   Sampler
	events    Events
	now       domain.Clock
	log       *slog.Logger
	diskPath  string
	interval  time.Duration
	cooldown  time.Duration
	retention time.Duration
	counter   Counter

	mu         sync.RWMutex
	thresholds Thresholds
	last       Snapshot
	lastAlert  map[string]time.Time
}

// NewMonitor returns a monitor. events may be nil (no alerts).
func NewMonitor(repo MetricRepository, sampler Sampler, events Events, now domain.Clock, log *slog.Logger,
	diskPath string, th Thresholds, interval, cooldown, retention time.Duration) *Monitor {
	return &Monitor{repo: repo, sampler: sampler, events: events, now: now, log: log, diskPath: diskPath,
		thresholds: th, interval: interval, cooldown: cooldown, retention: retention, lastAlert: map[string]time.Time{}}
}

// SetCounter wires the task manager in after construction.
func (m *Monitor) SetCounter(c Counter) { m.counter = c }

// SetThresholds updates alert thresholds at runtime.
func (m *Monitor) SetThresholds(th Thresholds) error {
	for _, v := range []float64{th.CPU, th.Memory, th.Disk} {
		if v < 0 || v > 100 {
			return fmt.Errorf("thresholds must be between 0 and 100")
		}
	}
	m.mu.Lock()
	m.thresholds = th
	m.mu.Unlock()
	return nil
}

// Run samples until ctx ends.
func (m *Monitor) Run(ctx context.Context) {
	m.Sample(ctx)
	t := time.NewTicker(m.interval)
	defer t.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Sample(ctx)
		case <-prune.C:
			m.prune(ctx)
		}
	}
}

// prune drops samples older than the retention period.
func (m *Monitor) prune(ctx context.Context) {
	if err := m.repo.DeleteBefore(ctx, m.now().Add(-m.retention)); err != nil && ctx.Err() == nil && m.log != nil {
		m.log.Warn("pruning host metrics failed", "err", err)
	}
}

// Sample takes one measurement, stores it and checks thresholds.
func (m *Monitor) Sample(ctx context.Context) Snapshot {
	st := m.sampler.Sample(m.diskPath)
	s := Snapshot{Hostname: st.Hostname, OS: runtime.GOOS, Arch: runtime.GOARCH, CPUCores: runtime.NumCPU(),
		CPUPercent: round1(st.CPUPercent), MemPercent: round1(st.MemPercent), MemUsedBytes: st.MemUsedBytes,
		MemTotalBytes: st.MemTotalBytes, DiskPercent: round1(st.DiskPercent), DiskUsedBytes: st.DiskUsedBytes,
		DiskTotalBytes: st.DiskTotalBytes, DiskPath: m.diskPath, Load1: st.Load1, SampledAt: m.now()}
	if m.counter != nil {
		s.ActiveSessions = m.counter.ActiveSessionCount()
		s.RunningTasks = m.counter.RunningTaskCount()
	}
	m.mu.RLock()
	s.Thresholds = m.thresholds
	m.mu.RUnlock()
	s.Exceeded = m.check(ctx, s)
	m.mu.Lock()
	m.last = s
	m.mu.Unlock()
	err := m.repo.Insert(ctx, domain.HostMetric{CPUPercent: s.CPUPercent, MemPercent: s.MemPercent, DiskPercent: s.DiskPercent,
		Load1: s.Load1, ActiveSessions: s.ActiveSessions, RunningTasks: s.RunningTasks, CreatedAt: s.SampledAt})
	if err != nil && ctx.Err() == nil && m.log != nil { // a cancelled ctx means hostd is stopping
		m.log.Warn("storing a host metric failed", "err", err)
	}
	return s
}

// check lists the metrics at or above their threshold and alerts for each one whose
// cooldown has passed.
func (m *Monitor) check(ctx context.Context, s Snapshot) []string {
	var exceeded []string
	checks := []struct {
		name      string
		value, th float64
	}{{"cpu", s.CPUPercent, s.Thresholds.CPU}, {"memory", s.MemPercent, s.Thresholds.Memory}, {"disk", s.DiskPercent, s.Thresholds.Disk}}
	for _, c := range checks {
		if c.th <= 0 || c.value < c.th {
			continue
		}
		exceeded = append(exceeded, c.name)
		now := m.now()
		m.mu.Lock()
		last := m.lastAlert[c.name]
		due := now.Sub(last) >= m.cooldown
		if due {
			m.lastAlert[c.name] = now
		}
		m.mu.Unlock()
		if due && m.events != nil {
			sev := event.SevWarning
			if c.value >= 98 {
				sev = event.SevCritical
			}
			_, err := m.events.Publish(ctx, event.Draft{Type: event.HostThreshold, Source: "resource-monitor", Severity: sev,
				Message: fmt.Sprintf("%s usage %.1f%% is above the %.0f%% threshold", c.name, c.value, c.th),
				Payload: map[string]any{"metric": c.name, "value": c.value, "threshold": c.th}})
			if err != nil && ctx.Err() == nil && m.log != nil {
				m.log.Warn("publishing a threshold alert failed", "metric", c.name, "err", err)
			}
		}
	}
	return exceeded
}

// Last returns the most recent sample (the host heartbeat).
func (m *Monitor) Last() Snapshot {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.last
}

// History returns samples newer than since, oldest first.
func (m *Monitor) History(ctx context.Context, since time.Time, limit int) ([]domain.HostMetric, error) {
	if limit <= 0 || limit > 2000 {
		limit = 240
	}
	out, err := m.repo.Recent(ctx, since, limit)
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, err
}

func round1(v float64) float64 { return float64(int(v*10+0.5)) / 10 }
