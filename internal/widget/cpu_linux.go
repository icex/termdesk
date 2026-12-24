//go:build linux

package widget

import (
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// cpuMeter turns the counters in /proc/stat, which run since boot, into
// current usage.
type cpuMeter struct {
	mu   sync.Mutex
	prev cpuTicks
}

type cpuTicks struct {
	total, idle float64
}

var systemCPU cpuMeter

// ReadCPUPercent returns the CPU usage since the previous call.
func ReadCPUPercent() float64 {
	return systemCPU.read("/proc/stat")
}

func (c *cpuMeter) read(path string) float64 {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := readCPUTicks(path)
	if c.prev.total == 0 && now.total > 0 {
		// Nothing to compare with yet: measure over a short interval.
		c.prev = now
		time.Sleep(200 * time.Millisecond)
		now = readCPUTicks(path)
	}
	total := now.total - c.prev.total
	idle := max(now.idle-c.prev.idle, 0) // iowait may decrease, see proc_stat(5)
	c.prev = now
	if total <= 0 {
		return 0
	}
	return (total - idle) / total * 100
}

func readCPUTicks(path string) cpuTicks {
	data, err := os.ReadFile(path)
	if err != nil {
		return cpuTicks{}
	}
	return parseCPUTicks(string(data))
}

func parseCPUTicks(data string) cpuTicks {
	line, _, _ := strings.Cut(data, "\n")
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return cpuTicks{}
	}
	var t cpuTicks
	// Fields 9 and 10, guest time, are already part of user and nice.
	for i := 1; i < min(len(fields), 9); i++ {
		v, _ := strconv.ParseFloat(fields[i], 64)
		t.total += v
		if i == 4 || i == 5 { // idle, iowait
			t.idle += v
		}
	}
	return t
}
