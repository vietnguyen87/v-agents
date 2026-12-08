// Package resource samples host CPU, memory and disk, stores the history and raises
// local notifications when configured thresholds are crossed.
package resource

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"runtime"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"
	"gorm.io/gorm"

	"personal-ai-workspace/internal/event"
	"personal-ai-workspace/internal/storage"
)

// Thresholds in percent. Zero disables a check.
type Thresholds struct {
	CPU    float64 `json:"cpu_percent"`
	Memory float64 `json:"memory_percent"`
	Disk   float64 `json:"disk_percent"`
}

// Counter supplies agent session and task counts from the task manager.
type Counter interface {
	ActiveSessionCount() int
	RunningTaskCount() int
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
	db        *gorm.DB
	bus       *event.Bus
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

func NewMonitor(db *gorm.DB, bus *event.Bus, log *slog.Logger, diskPath string, th Thresholds, interval, cooldown, retention time.Duration) *Monitor {
	return &Monitor{db: db, bus: bus, log: log, diskPath: diskPath, thresholds: th, interval: interval,
		cooldown: cooldown, retention: retention, lastAlert: map[string]time.Time{}}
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
	m.Sample()
	t := time.NewTicker(m.interval)
	defer t.Stop()
	prune := time.NewTicker(time.Hour)
	defer prune.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			m.Sample()
		case <-prune.C:
			m.db.Where("created_at < ?", time.Now().UTC().Add(-m.retention)).Delete(&storage.HostMetric{})
		}
	}
}

// Sample takes one measurement, stores it and checks thresholds.
func (m *Monitor) Sample() Snapshot {
	s := Snapshot{OS: runtime.GOOS, Arch: runtime.GOARCH, CPUCores: runtime.NumCPU(), DiskPath: m.diskPath, SampledAt: time.Now().UTC()}
	s.Hostname, _ = os.Hostname()
	if p, err := cpu.Percent(200*time.Millisecond, false); err == nil && len(p) > 0 {
		s.CPUPercent = round1(p[0])
	}
	if v, err := mem.VirtualMemory(); err == nil {
		s.MemPercent, s.MemUsedBytes, s.MemTotalBytes = round1(v.UsedPercent), v.Used, v.Total
	}
	if d, err := disk.Usage(m.diskPath); err == nil {
		s.DiskPercent, s.DiskUsedBytes, s.DiskTotalBytes = round1(d.UsedPercent), d.Used, d.Total
	}
	if l, err := load.Avg(); err == nil {
		s.Load1 = l.Load1
	}
	if m.counter != nil {
		s.ActiveSessions = m.counter.ActiveSessionCount()
		s.RunningTasks = m.counter.RunningTaskCount()
	}
	m.mu.RLock()
	s.Thresholds = m.thresholds
	m.mu.RUnlock()
	s.Exceeded = m.check(s)
	m.mu.Lock()
	m.last = s
	m.mu.Unlock()
	m.db.Create(&storage.HostMetric{CPUPercent: s.CPUPercent, MemPercent: s.MemPercent, DiskPercent: s.DiskPercent,
		Load1: s.Load1, ActiveSessions: s.ActiveSessions, RunningTasks: s.RunningTasks, CreatedAt: s.SampledAt})
	return s
}

func (m *Monitor) check(s Snapshot) []string {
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
		m.mu.Lock()
		last := m.lastAlert[c.name]
		due := time.Since(last) >= m.cooldown
		if due {
			m.lastAlert[c.name] = time.Now()
		}
		m.mu.Unlock()
		if due && m.bus != nil {
			sev := event.SevWarning
			if c.value >= 98 {
				sev = event.SevCritical
			}
			m.bus.Publish(context.Background(), event.Draft{Type: event.HostThreshold, Source: "resource-monitor", Severity: sev,
				Message: fmt.Sprintf("%s usage %.1f%% is above the %.0f%% threshold", c.name, c.value, c.th),
				Payload: map[string]any{"metric": c.name, "value": c.value, "threshold": c.th}})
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
func (m *Monitor) History(since time.Time, limit int) ([]storage.HostMetric, error) {
	if limit <= 0 || limit > 2000 {
		limit = 240
	}
	var out []storage.HostMetric
	err := m.db.Where("created_at >= ?", since).Order("id DESC").Limit(limit).Find(&out).Error
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out, err
}

func round1(v float64) float64 { return float64(int(v*10+0.5)) / 10 }
