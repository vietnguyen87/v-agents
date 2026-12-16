// Package sysmetrics reads host CPU, memory, disk and load with gopsutil. It implements
// resource.Sampler.
package sysmetrics

import (
	"os"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/disk"
	"github.com/shirou/gopsutil/v4/load"
	"github.com/shirou/gopsutil/v4/mem"

	"github.com/vietnguyen87/v-agents/internal/resource"
)

// Sampler implements resource.Sampler on the running host.
type Sampler struct{}

// Sample reads the host. CPU use is measured over 200ms, so a call blocks that long. A
// reading that fails stays zero.
func (Sampler) Sample(diskPath string) resource.SystemStats {
	var s resource.SystemStats
	s.Hostname, _ = os.Hostname()
	if p, err := cpu.Percent(200*time.Millisecond, false); err == nil && len(p) > 0 {
		s.CPUPercent = p[0]
	}
	if v, err := mem.VirtualMemory(); err == nil {
		s.MemPercent, s.MemUsedBytes, s.MemTotalBytes = v.UsedPercent, v.Used, v.Total
	}
	if d, err := disk.Usage(diskPath); err == nil {
		s.DiskPercent, s.DiskUsedBytes, s.DiskTotalBytes = d.UsedPercent, d.Used, d.Total
	}
	if l, err := load.Avg(); err == nil {
		s.Load1 = l.Load1
	}
	return s
}
