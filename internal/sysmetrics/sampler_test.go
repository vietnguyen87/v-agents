package sysmetrics

import (
	"os"
	"testing"
)

// The host this test runs on has a name, memory and a disk.
func TestSampleReadsTheHost(t *testing.T) {
	dir, _ := os.Getwd()
	s := Sampler{}.Sample(dir)
	if s.Hostname == "" || s.MemTotalBytes == 0 || s.DiskTotalBytes == 0 {
		t.Fatalf("sample = %+v", s)
	}
	if s.MemPercent <= 0 || s.MemPercent > 100 || s.DiskPercent < 0 || s.DiskPercent > 100 {
		t.Fatalf("percentages out of range: %+v", s)
	}
}
