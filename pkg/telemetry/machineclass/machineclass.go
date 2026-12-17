// Package machineclass detects the coarse hardware class of the machine and
// returns it as OTel resource attributes (contract section 4), so field
// performance can be sliced by "what kind of machine" without identifying it.
//
// The classes are deliberately coarse:
//
//	omniview.machine.cpu_class  c1-2 | c3-4 | c5-8 | c9-16 | c17+   (logical CPUs)
//	omniview.machine.mem_class  m4 | m8 | m16 | m32 | m64+          (physical RAM, GiB)
//	omniview.machine.perf_tier  low | mid | high
//
// Memory rounding: operating systems report slightly less than the installed
// RAM (firmware and GPU reservations), so an "8 GiB" laptop reports ~7.6 GiB.
// A machine is placed in bucket b when it reports at least 85% of b GiB; so
// 7.6 GiB is m8 and 13.9 GiB is m16. Anything below 6.8 GiB is m4.
//
// Perf tier scoring: cpu points are 0..4 for c1-2..c17+, memory points are
// 0..4 for m4..m64+, and running on battery or in a low-power mode costs one
// point. score <= 2 is low, 3..5 is mid, >= 6 is high. Examples: 4 cores/8 GiB
// = 1+1 = low; 8 cores/16 GiB = 2+2 = mid; 10 cores/16 GiB = 3+2 = mid;
// 12 cores/32 GiB = 3+3 = high; 16 cores/64 GiB = 3+4 = high. When memory is
// unknown the cpu points are doubled.
//
// Detection is best effort and never fails: unknown values fall back to the
// lowest class, which errs towards "this machine is slow".
package machineclass

import (
	"bufio"
	"runtime"
	"strconv"
	"strings"

	"go.opentelemetry.io/otel/attribute"
)

// Attribute keys (registry resource keys).
const (
	KeyOSType        = "os.type"
	KeyOSVersion     = "os.version"
	KeyHostArch      = "host.arch"
	KeyCPUClass      = "omniview.machine.cpu_class"
	KeyMemClass      = "omniview.machine.mem_class"
	KeyPerfTier      = "omniview.machine.perf_tier"
	KeyWebviewEngine = "omniview.webview.engine"
	KeyRefreshClass  = "omniview.display.refresh_class"
)

// Info is what Detect found.
type Info struct {
	LogicalCPUs   int
	TotalMemBytes uint64 // 0 when unknown
	OS            string // runtime.GOOS
	Arch          string // runtime.GOARCH
	OSVersion     string // major.minor, "" when unknown
	OnBattery     bool   // best effort (Linux only today)
	LowPower      bool   // set by the caller (e.g. macOS low power mode from the UI)
}

// Detect inspects the current machine.
func Detect() Info {
	mem, _ := totalMemory()
	return Info{
		LogicalCPUs:   runtime.NumCPU(),
		TotalMemBytes: mem,
		OS:            runtime.GOOS,
		Arch:          runtime.GOARCH,
		OSVersion:     OSVersionMajorMinor(osVersion()),
		OnBattery:     onBattery(),
	}
}

// Class boundaries and scoring weights (see package doc).
const (
	cpuMaxC1to2  = 2
	cpuMaxC3to4  = 4
	cpuMaxC5to8  = 8
	cpuMaxC9to16 = 16

	gib          = 1 << 30
	memTolerance = 0.85
	memMinM8     = 8 * memTolerance  // GiB
	memMinM16    = 16 * memTolerance // GiB
	memMinM32    = 32 * memTolerance // GiB
	memMinM64    = 64 * memTolerance // GiB

	// unknownMemCPUWeight multiplies the cpu points when memory is unknown.
	unknownMemCPUWeight = 2
	tierLowMaxScore     = 2
	tierMidMaxScore     = 5

	refreshMin144 = 139
	refreshMin90  = 85
)

// cpuLevel returns 0..4 for c1-2..c17+; the level is also the class's perf points.
func cpuLevel(n int) int {
	bounds := [...]int{cpuMaxC1to2, cpuMaxC3to4, cpuMaxC5to8, cpuMaxC9to16}
	for i, maxCPUs := range bounds {
		if n <= maxCPUs {
			return i
		}
	}
	return len(bounds)
}

// memLevel returns 0..4 for m4..m64+; the level is also the class's perf points.
func memLevel(bytes uint64) int {
	g := float64(bytes) / gib
	level := 0
	for i, minGiB := range [...]float64{memMinM8, memMinM16, memMinM32, memMinM64} {
		if g >= minGiB {
			level = i + 1
		}
	}
	return level
}

// CPUClass buckets logical CPUs.
func CPUClass(n int) string {
	classes := [...]string{"c1-2", "c3-4", "c5-8", "c9-16", "c17+"}
	return classes[cpuLevel(n)]
}

// MemClass buckets total memory with an 85% tolerance (see package doc).
func MemClass(bytes uint64) string {
	classes := [...]string{"m4", "m8", "m16", "m32", "m64+"}
	return classes[memLevel(bytes)]
}

// Score returns the perf score used by PerfTier. memBytes 0 means unknown.
func Score(cpus int, memBytes uint64, lowPower bool) int {
	c := cpuLevel(cpus)
	s := c * unknownMemCPUWeight
	if memBytes > 0 {
		s = c + memLevel(memBytes)
	}
	if lowPower {
		s--
	}
	return s
}

// PerfTier maps cpus and memory to low | mid | high.
func PerfTier(cpus int, memBytes uint64, lowPower bool) string {
	switch s := Score(cpus, memBytes, lowPower); {
	case s <= tierLowMaxScore:
		return "low"
	case s <= tierMidMaxScore:
		return "mid"
	default:
		return "high"
	}
}

// CPUClass of i.
func (i Info) CPUClass() string { return CPUClass(i.LogicalCPUs) }

// MemClass of i ("m4" when unknown).
func (i Info) MemClass() string { return MemClass(i.TotalMemBytes) }

// PerfTier of i.
func (i Info) PerfTier() string {
	return PerfTier(i.LogicalCPUs, i.TotalMemBytes, i.OnBattery || i.LowPower)
}

// WebviewEngine returns the webview engine Wails uses on goos.
func WebviewEngine(goos string) string {
	switch goos {
	case "darwin":
		return "wkwebview"
	case "windows":
		return "webview2"
	default:
		return "webkitgtk"
	}
}

// RefreshClass buckets a display refresh rate in Hz (reported by the frontend).
func RefreshClass(hz float64) string {
	switch {
	case hz >= refreshMin144:
		return "r144+"
	case hz >= refreshMin90:
		return "r90-120"
	default:
		return "r60"
	}
}

// Attributes returns the resource attributes for i. os.version is omitted when
// unknown. The display refresh class is reported by the frontend, not here.
func (i Info) Attributes() []attribute.KeyValue {
	kv := []attribute.KeyValue{
		attribute.String(KeyOSType, i.OS),
		attribute.String(KeyHostArch, i.Arch),
		attribute.String(KeyCPUClass, i.CPUClass()),
		attribute.String(KeyMemClass, i.MemClass()),
		attribute.String(KeyPerfTier, i.PerfTier()),
		attribute.String(KeyWebviewEngine, WebviewEngine(i.OS)),
	}
	if i.OSVersion != "" {
		kv = append(kv, attribute.String(KeyOSVersion, i.OSVersion))
	}
	return kv
}

const (
	// majorMinorParts is the number of dot-separated parts kept in os.version.
	majorMinorParts = 2
	// meminfoMinFields is the field count of a "MemTotal: <n> kB" line, unit aside.
	meminfoMinFields = 2
	bytesPerKiB      = 1024
)

// OSVersionMajorMinor reduces a version such as "14.5.1", "10.0.22631" or
// "6.8.0-45-generic" to "major.minor". Inputs without a leading number give "".
func OSVersionMajorMinor(v string) string {
	v = strings.TrimSpace(v)
	if v == "" || v[0] < '0' || v[0] > '9' {
		return ""
	}
	end := 0
	dots := 0
	for end < len(v) {
		c := v[end]
		if c == '.' {
			dots++
			if dots == majorMinorParts {
				break
			}
		} else if c < '0' || c > '9' {
			break
		}
		end++
	}
	out := strings.TrimSuffix(v[:end], ".")
	if out == "" {
		return ""
	}
	if !strings.Contains(out, ".") {
		out += ".0"
	}
	return out
}

// parseMeminfo extracts MemTotal (kB) from /proc/meminfo content.
func parseMeminfo(content string) (uint64, bool) {
	sc := bufio.NewScanner(strings.NewReader(content))
	for sc.Scan() {
		line := sc.Text()
		if !strings.HasPrefix(line, "MemTotal:") {
			continue
		}
		f := strings.Fields(line)
		if len(f) < meminfoMinFields {
			return 0, false
		}
		kb, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil {
			return 0, false
		}
		return kb * bytesPerKiB, true
	}
	return 0, false
}

// parseOSRelease extracts VERSION_ID from /etc/os-release content.
func parseOSRelease(content string) string {
	for _, line := range strings.Split(content, "\n") {
		if v, ok := strings.CutPrefix(line, "VERSION_ID="); ok {
			return strings.Trim(strings.TrimSpace(v), `"'`)
		}
	}
	return ""
}
