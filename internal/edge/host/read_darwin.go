package host

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"syscall"
	"time"
)

// Read asks the kernel itself; only the heat needs a program. dir is a folder
// on the disk to watch.
func Read(ctx context.Context, dir string) Sample {
	s := Sample{Cores: runtime.NumCPU(), Errs: map[string]error{}}
	if v, err := syscall.SysctlUint32("kern.memorystatus_vm_pressure_level"); err != nil {
		s.Errs[Pressure] = err
	} else {
		s.Pressure = int(v)
	}
	// struct xsw_usage { u64 total, avail, used; u32 pagesize; bool encrypted }
	if b, err := sysctl("vm.swapusage", 24); err != nil {
		s.Errs[Swap] = err
	} else {
		s.Swap = binary.LittleEndian.Uint64(b[16:])
	}
	if b, err := sysctl("vm.loadavg", 24); err != nil {
		s.Errs[Load] = err
	} else if s.Load5, err = parseLoad(b); err != nil {
		s.Errs[Load] = err
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		s.Errs[Disk] = err
	} else {
		s.DiskFree = st.Bavail * uint64(st.Bsize)
	}
	v, err := speed(ctx)
	if s.Speed = v; err != nil {
		s.Errs[Heat] = err
	}
	return s
}

// sysctl reads a binary value. syscall.Sysctl takes one trailing NUL away,
// as from a string, so the missing bytes are zeros.
func sysctl(name string, size int) ([]byte, error) {
	v, err := syscall.Sysctl(name)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	if len(v) < size-1 {
		return nil, fmt.Errorf("%s: %d bytes", name, len(v))
	}
	return append([]byte(v), 0), nil
}

// parseLoad takes the 5-minute one of struct loadavg { u32 ldavg[3]; long fscale }.
func parseLoad(b []byte) (float64, error) {
	scale := binary.LittleEndian.Uint64(b[16:])
	if scale == 0 {
		return 0, errors.New("vm.loadavg has no scale")
	}
	return float64(binary.LittleEndian.Uint32(b[4:])) / float64(scale), nil
}

var speedLimit = regexp.MustCompile(`CPU_Speed_Limit\s*=\s*(\d+)`)

func speed(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/bin/pmset", "-g", "therm").Output()
	if err != nil {
		return 0, fmt.Errorf("pmset: %w", err)
	}
	return parseSpeed(out), nil
}

// parseSpeed is 100 when macOS has noted no limit since it started.
func parseSpeed(out []byte) int {
	m := speedLimit.FindSubmatch(out)
	if m == nil {
		return 100
	}
	n, err := strconv.Atoi(string(m[1]))
	if err != nil {
		return 100
	}
	return n
}
