package domain

import "time"

// HostMetric is one stored host resource sample.
type HostMetric struct {
	ID             int64
	CPUPercent     float64
	MemPercent     float64
	DiskPercent    float64
	Load1          float64
	ActiveSessions int
	RunningTasks   int
	CreatedAt      time.Time
}
