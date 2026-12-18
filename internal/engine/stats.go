package engine

import (
	"bufio"
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/moby/moby/client"

	"webforge/internal/core"
)

var loopback = netip.MustParseAddr("127.0.0.1")

// HostStats combines the engine's /info (CPUs, running count, storage root)
// with host /proc (memory, CPU busy %) and statfs of the storage root.
func (e *Engine) HostStats(ctx context.Context) (core.HostStats, error) {
	info, err := e.cli.Info(ctx, client.InfoOptions{})
	if err != nil {
		return core.HostStats{}, fmt.Errorf("engine info: %w", err)
	}
	e.detect(ctx)
	st := core.HostStats{
		CPUs:          info.Info.NCPU,
		MemTotalMB:    info.Info.MemTotal / (1 << 20),
		RunningCount:  info.Info.ContainersRunning,
		EngineName:    e.name,
		EngineVersion: e.version,
	}
	if e.version == "" {
		st.EngineVersion = info.Info.ServerVersion
	}

	if total, avail, err := readMeminfo(filepath.Join(e.opts.ProcRoot, "meminfo")); err == nil {
		st.MemTotalMB, st.MemUsedMB = total/1024, (total-avail)/1024
	}
	if pct, err := cpuPercent(ctx, filepath.Join(e.opts.ProcRoot, "stat"), 200*time.Millisecond); err == nil {
		st.CPUPercent = pct
	}
	if info.Info.DockerRootDir != "" {
		var fs syscall.Statfs_t
		if syscall.Statfs(info.Info.DockerRootDir, &fs) == nil {
			bs := uint64(fs.Bsize)
			st.DiskTotalGB = int64(fs.Blocks * bs >> 30)
			st.DiskUsedGB = int64((fs.Blocks - fs.Bavail) * bs >> 30)
		}
	}
	return st, nil
}

// readMeminfo returns MemTotal and MemAvailable in kB.
func readMeminfo(path string) (total, avail int64, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) < 2 {
			continue
		}
		n, _ := strconv.ParseInt(fields[1], 10, 64)
		switch fields[0] {
		case "MemTotal:":
			total = n
		case "MemAvailable:":
			avail = n
		}
	}
	if total == 0 {
		return 0, 0, fmt.Errorf("no MemTotal in %s", path)
	}
	return total, avail, sc.Err()
}

// cpuPercent samples the aggregate "cpu" line of /proc/stat twice.
func cpuPercent(ctx context.Context, path string, window time.Duration) (float64, error) {
	idle1, total1, err := readCPU(path)
	if err != nil {
		return 0, err
	}
	select {
	case <-ctx.Done():
		return 0, ctx.Err()
	case <-time.After(window):
	}
	idle2, total2, err := readCPU(path)
	if err != nil {
		return 0, err
	}
	dt := total2 - total1
	if dt <= 0 {
		return 0, nil
	}
	return 100 * float64(dt-(idle2-idle1)) / float64(dt), nil
}

func readCPU(path string) (idle, total int64, err error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, err
	}
	line, _, _ := strings.Cut(string(b), "\n")
	fields := strings.Fields(line)
	if len(fields) < 5 || fields[0] != "cpu" {
		return 0, 0, fmt.Errorf("unexpected %s", path)
	}
	for i, f := range fields[1:] {
		n, _ := strconv.ParseInt(f, 10, 64)
		total += n
		if i == 3 || i == 4 { // idle + iowait
			idle += n
		}
	}
	return idle, total, nil
}
