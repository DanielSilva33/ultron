package host

import (
	"encoding/binary"
	"math"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The kernel's structs are read by hand: hold them against the system's tool.
func TestReadAgreesWithSysctl(t *testing.T) {
	s := Read(t.Context(), t.TempDir())
	if len(s.Errs) > 0 {
		t.Fatalf("errors: %v", s.Errs)
	}
	ask := func(name, re string) float64 {
		out, err := exec.Command("sysctl", "-n", name).Output()
		if err != nil {
			t.Fatal(err)
		}
		m := regexp.MustCompile(re).FindStringSubmatch(string(out))
		if m == nil {
			t.Fatalf("%s: %q", name, out)
		}
		v, _ := strconv.ParseFloat(strings.Replace(m[1], ",", ".", 1), 64)
		return v
	}
	if want := ask("vm.swapusage", `used = ([\d.,]+)M`); math.Abs(float64(s.Swap)/(1<<20)-want) > 512 {
		t.Errorf("swap %d, sysctl says %.0f MB", s.Swap, want)
	}
	if want := ask("vm.loadavg", `\{ [\d.,]+ ([\d.,]+)`); math.Abs(s.Load5-want) > 1 {
		t.Errorf("load %v, sysctl says %v", s.Load5, want)
	}
	if want := ask("hw.logicalcpu", `(\d+)`); s.Cores != int(want) {
		t.Errorf("%d cores, sysctl says %v", s.Cores, want)
	}
	if s.Pressure != 1 && s.Pressure != 2 && s.Pressure != 4 {
		t.Errorf("pressure %d", s.Pressure)
	}
	if s.DiskFree < 1e6 || s.DiskFree > 1e15 || s.Speed < 1 || s.Speed > 100 {
		t.Errorf("disk %d, speed %d", s.DiskFree, s.Speed)
	}
	if s := Read(t.Context(), "/no/such/folder"); s.Errs[Disk] == nil {
		t.Error("a disk that is not there was read")
	}
}

// The three averages are often near each other: fixed bytes tell them apart.
func TestParseLoad(t *testing.T) {
	b := make([]byte, 24)
	for i, v := range []uint32{1, 2, 3} {
		binary.LittleEndian.PutUint32(b[4*i:], v*2048)
	}
	if _, err := parseLoad(b); err == nil {
		t.Error("no scale, and a load")
	}
	binary.LittleEndian.PutUint64(b[16:], 2048)
	if got, err := parseLoad(b); got != 2 || err != nil {
		t.Errorf("%v, %v", got, err)
	}
}

func TestParseSpeed(t *testing.T) {
	for out, want := range map[string]int{
		"Note: No CPU power status has been recorded\n":                                    100,
		"CPU_Scheduler_Limit \t= 100\nCPU_Available_CPUs \t= 10\nCPU_Speed_Limit \t= 62\n": 62,
	} {
		if got := parseSpeed([]byte(out)); got != want {
			t.Errorf("%q: %d, want %d", out, got, want)
		}
	}
}
