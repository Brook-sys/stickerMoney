//go:build linux

// Package capacity provides conservative sizing and coarse runtime diagnostics.
package capacity

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const MiB = 1 << 20
const Reserve = 128 * MiB
const PerWorker = 192 * MiB // Initial budget, not a benchmark or a per-process limit.

// Limits are effective only for the cgroup visible under /sys/fs/cgroup.
// If no finite container memory limit is available, choose one worker by default.
func Workers(override int) (int, error) {
	n := 1
	if ram := number("memory.max"); ram > 0 {
		cpu := runtime.GOMAXPROCS(0)
		if f := strings.Fields(read("cpu.max")); len(f) == 2 {
			quota, e1 := strconv.Atoi(f[0])
			period, e2 := strconv.Atoi(f[1])
			if e1 == nil && e2 == nil && quota > 0 && period > 0 {
				cpu = min(cpu, max(1, quota/period))
			}
		}
		if ram < Reserve+PerWorker {
			return 0, errors.New("limite de memória abaixo do orçamento experimental de 320 MiB")
		}
		n = min(cpu, int((ram-Reserve)/PerWorker), 8)
	}
	if override < 0 || override > 8 {
		return 0, errors.New("workers deve estar entre 0 e 8")
	}
	if override > 0 {
		if ram := number("memory.max"); ram > 0 && int64(Reserve+override*PerWorker) > ram {
			return 0, errors.New("workers excedem orçamento de memória")
		}
		return override, nil
	}
	return n, nil
}

type Snapshot struct {
	MemoryBytes, MemoryLimitBytes, CPUUsageMicros, FreeDiskBytes int64
	At                                                           time.Time
}

func Sample(dir string) Snapshot {
	s := Snapshot{MemoryBytes: number("memory.current"), MemoryLimitBytes: number("memory.max"), At: time.Now()}
	fields := strings.Fields(read("cpu.stat"))
	for i := 0; i+1 < len(fields); i += 2 {
		if fields[i] == "usage_usec" {
			s.CPUUsageMicros, _ = strconv.ParseInt(fields[i+1], 10, 64)
		}
	}
	var fs syscall.Statfs_t
	if syscall.Statfs(dir, &fs) == nil {
		s.FreeDiskBytes = int64(fs.Bavail) * int64(fs.Bsize)
	}
	return s
}

func read(name string) string {
	b, _ := os.ReadFile(filepath.Join("/sys/fs/cgroup", name))
	return strings.TrimSpace(string(b))
}
func number(name string) int64 { n, _ := strconv.ParseInt(read(name), 10, 64); return n }
