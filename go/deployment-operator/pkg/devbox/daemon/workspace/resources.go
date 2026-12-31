package workspace

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/daemon/cgroup"
)

// Resources is what the box's processes get, as seen from inside it. Zero means unknown.
type Resources struct {
	CPUs float64
	// Memory and Disk are bytes; Disk is the size of the filesystem holding the home directory.
	Memory uint64
	Disk   uint64
	// MemoryCap is the memory.max of the workload cgroup agents, terminals and Docker run in (package cgroup), or 0
	// when the box has no cap.
	MemoryCap uint64
	// TmpInMemory is whether /tmp is a tmpfs, so what's written there takes memory rather than disk.
	TmpInMemory bool
}

// tmpfsMagic is statfs's f_type for tmpfs (linux/magic.h TMPFS_MAGIC).
const tmpfsMagic = 0x01021994

// tmpDir is the directory the instructions steer agents away from.
const tmpDir = "/tmp"

// DetectResources reads the box's CPU and memory limits (cgroup v2, else the machine's), its home disk's size and whether
// /tmp is held in memory.
func DetectResources(home string) Resources {
	res := detectResources("/sys/fs/cgroup", "/proc", home)
	// /tmp itself, not os.TempDir(): the instructions are about /tmp, whatever TMPDIR the daemon happens to have
	res.TmpInMemory = isTmpfs(tmpDir)
	return res
}

// EnsureSharedTmp gives /tmp the sticky, world writable mode it conventionally has.  A tmpfs is created that way, but the
// directory a volume mounted at /tmp is created as is 0777, so any user could remove another's files and tools which
// check for the sticky bit would complain.  A restore re-applies the mode a snapshot recorded, so it only has to be done
// once.
func EnsureSharedTmp() error { return ensureSharedTmp(tmpDir) }

func ensureSharedTmp(path string) error {
	if isTmpfs(path) {
		return nil
	}
	return chmodShared(path)
}

func chmodShared(path string) error {
	const want = os.ModeSticky | 0o777
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	if st.Mode()&(os.ModeSticky|os.ModePerm) == want {
		return nil
	}
	return os.Chmod(path, want)
}

func isTmpfs(path string) bool {
	var st syscall.Statfs_t
	return syscall.Statfs(path, &st) == nil && int64(st.Type) == tmpfsMagic
}

func detectResources(root, proc, home string) Resources {
	res := Resources{CPUs: float64(runtime.NumCPU()), Memory: memTotal(proc)}
	if q := cgroupCPUs(root); q > 0 && q < res.CPUs {
		res.CPUs = q
	}
	if l := cgroupUint(filepath.Join(root, "memory.max")); l > 0 && (res.Memory == 0 || l < res.Memory) {
		res.Memory = l
	}
	res.MemoryCap = cgroupUint(cgroup.WorkloadMemoryMax(root))
	var st syscall.Statfs_t
	if home != "" && syscall.Statfs(home, &st) == nil {
		res.Disk = uint64(st.Blocks) * uint64(st.Bsize)
	}
	return res
}

// cgroupCPUs is cpu.max's quota in CPUs ("<quota> <period>"), or 0 when unlimited or unreadable.
func cgroupCPUs(cgroup string) float64 {
	raw, err := os.ReadFile(filepath.Join(cgroup, "cpu.max"))
	if err != nil {
		return 0
	}
	f := strings.Fields(string(raw))
	if len(f) != 2 {
		return 0
	}
	quota, err1 := strconv.ParseFloat(f[0], 64)
	period, err2 := strconv.ParseFloat(f[1], 64)
	if err1 != nil || err2 != nil || period <= 0 {
		return 0
	}
	return quota / period
}

// cgroupUint reads a cgroup limit file, or 0 when it's "max" or unreadable.
func cgroupUint(path string) uint64 {
	raw, err := os.ReadFile(path)
	if err != nil {
		return 0
	}
	v, _ := strconv.ParseUint(strings.TrimSpace(string(raw)), 10, 64)
	return v
}

func memTotal(proc string) uint64 {
	f, err := os.Open(filepath.Join(proc, "meminfo"))
	if err != nil {
		return 0
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if rest, ok := strings.CutPrefix(sc.Text(), "MemTotal:"); ok {
			kb, _ := strconv.ParseUint(strings.TrimSuffix(strings.TrimSpace(rest), " kB"), 10, 64)
			return kb * 1024
		}
	}
	return 0
}

// resourcesSection tells agents the box's size, so they fit heavy work to it.
func resourcesSection(res Resources) string {
	var parts []string
	if res.CPUs > 0 {
		unit := "CPUs"
		if res.CPUs == 1 {
			unit = "CPU"
		}
		parts = append(parts, strconv.FormatFloat(res.CPUs, 'f', -1, 64)+" "+unit)
	}
	if res.Memory > 0 {
		parts = append(parts, size(res.Memory, 1)+" of memory")
	}
	if res.Disk > 0 {
		parts = append(parts, "a "+size(res.Disk, 0)+" disk for ~")
	}
	if len(parts) == 0 {
		return ""
	}
	have := parts[0]
	if len(parts) > 1 {
		have = strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
	}
	return "\n## Resources\n\nThis box has " + have + `. Fit heavy work to it: cap build and test parallelism at the CPU
count, and check free space with ` + "`df -h ~`" + ` before large downloads or builds.

Memory is the limit that bites. Package installs, compilers, test suites with their databases and Docker builds can
each take several GiB, so run them one at a time, not in parallel or together in the background, and check ` +
		"`free -g`" + ` before starting another. ` + memoryConsequence(res) + `

` + scratchSpace(res) + `

If a task needs more than the box has, say so instead of letting it run out of memory or disk.
`
}

// scratchSpace steers build caches and scratch files onto the home disk: agents reach for /tmp by habit, and it isn't
// where the box's disk is.
func scratchSpace(res Resources) string {
	why := "it isn't the box's disk and isn't sized for them"
	if res.TmpInMemory {
		why = "on this box it's a tmpfs, so everything written there is held in memory and counts against the limit above"
	}
	return "The box's disk is mounted at ~. Keep build caches, build output, scratch files and downloads under it (for " +
		"example ~/.cache, or a directory like ~/.tmp passed as TMPDIR), not in /tmp: " + why + "."
}

// memoryConsequence says what running out of memory does, which is what makes agents take the advice above seriously.
func memoryConsequence(res Resources) string {
	if res.MemoryCap > 0 {
		return "Everything you start shares a " + size(res.MemoryCap, 1) + " memory cap: past it the kernel kills the " +
			"largest process (you'll see `Killed`, or exit code 137). Run it again on its own, with less parallelism."
	}
	return "Running out of memory kills the whole box and restores it from its last snapshot: running work, " +
		"background jobs and unanswered questions are lost."
}

// size formats bytes in GiB (MiB below 1 GiB) with up to decimals places.
func size(b uint64, decimals int) string {
	const gib = 1 << 30
	if b < gib {
		return fmt.Sprintf("%d MiB", b>>20)
	}
	return strconv.FormatFloat(roundTo(float64(b)/gib, decimals), 'f', -1, 64) + " GiB"
}

func roundTo(v float64, decimals int) float64 {
	p := 1.0
	for range decimals {
		p *= 10
	}
	return float64(int64(v*p+0.5)) / p
}
