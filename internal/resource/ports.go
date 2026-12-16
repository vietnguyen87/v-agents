package resource

import (
	"context"
	"time"

	"github.com/vietnguyen87/v-agents/internal/domain"
	"github.com/vietnguyen87/v-agents/internal/event"
)

// MetricRepository keeps host samples. It joins the transaction carried in ctx.
type MetricRepository interface {
	Insert(ctx context.Context, m domain.HostMetric) error
	// Recent returns at most limit samples created at or after since, newest first.
	Recent(ctx context.Context, since time.Time, limit int) ([]domain.HostMetric, error)
	// DeleteBefore removes samples created before cutoff.
	DeleteBefore(ctx context.Context, cutoff time.Time) error
}

// Sampler reads the host's current resource use. A value it cannot read stays zero.
type Sampler interface {
	Sample(diskPath string) SystemStats
}

// SystemStats is one raw reading of the host, before rounding.
type SystemStats struct {
	Hostname                      string
	CPUPercent                    float64
	MemPercent                    float64
	MemUsedBytes, MemTotalBytes   uint64
	DiskPercent                   float64
	DiskUsedBytes, DiskTotalBytes uint64
	Load1                         float64
}

// Counter supplies agent session and task counts from the task manager.
type Counter interface {
	ActiveSessionCount() int
	RunningTaskCount() int
}

// Events publishes threshold alerts.
type Events interface {
	Publish(ctx context.Context, d event.Draft) (domain.Event, error)
}
