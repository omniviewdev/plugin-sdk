package machineclass_test

import (
	"runtime"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/machineclass"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/registry"
)

const gib = 1 << 30

func TestCPUClass(t *testing.T) {
	cases := map[int]string{
		0: "c1-2", 1: "c1-2", 2: "c1-2", 3: "c3-4", 4: "c3-4", 5: "c5-8", 8: "c5-8",
		9: "c9-16", 16: "c9-16", 17: "c17+", 128: "c17+",
	}
	for n, want := range cases {
		if got := machineclass.CPUClass(n); got != want {
			t.Errorf("CPUClass(%d) = %s, want %s", n, got, want)
		}
	}
}

func TestMemClass(t *testing.T) {
	cases := []struct {
		bytes uint64
		want  string
	}{
		{0, "m4"},
		{2 * gib, "m4"},
		{4 * gib, "m4"},
		{6 * gib, "m4"},
		{7_600 * (1 << 20), "m8"}, // 8 gib laptop reporting ~7.4 gib
		{8 * gib, "m8"},
		{12 * gib, "m8"},
		{14_000 * (1 << 20), "m16"}, // 16 gib machine reporting ~13.7 gib
		{13_500 * (1 << 20), "m8"},
		{16 * gib, "m16"},
		{24 * gib, "m16"},
		{31 * gib, "m32"},
		{48 * gib, "m32"},
		{63 * gib, "m64+"},
		{512 * gib, "m64+"},
	}
	for _, c := range cases {
		if got := machineclass.MemClass(c.bytes); got != c.want {
			t.Errorf("MemClass(%.1f gib) = %s, want %s", float64(c.bytes)/gib, got, c.want)
		}
	}
}

func TestPerfTier(t *testing.T) {
	cases := []struct {
		name     string
		cpus     int
		mem      uint64
		lowPower bool
		want     string
	}{
		{"2c/4G netbook", 2, 4 * gib, false, "low"},
		{"4c/8G laptop", 4, 8 * gib, false, "low"},
		{"4c/16G", 4, 16 * gib, false, "mid"},
		{"8c/16G", 8, 16 * gib, false, "mid"},
		{"8c/16G on battery", 8, 16 * gib, true, "mid"},
		{"10c/16G M-series", 10, 16 * gib, false, "mid"},
		{"12c/32G", 12, 32 * gib, false, "high"},
		{"12c/32G on battery", 12, 32 * gib, true, "mid"},
		{"16c/64G workstation", 16, 64 * gib, false, "high"},
		{"32c/128G", 32, 128 * gib, false, "high"},
		{"8c unknown mem", 8, 0, false, "mid"},
		{"2c unknown mem", 2, 0, false, "low"},
		{"24c unknown mem", 24, 0, false, "high"},
	}
	for _, c := range cases {
		if got := machineclass.PerfTier(c.cpus, c.mem, c.lowPower); got != c.want {
			t.Errorf("%s: PerfTier = %s (score %d), want %s", c.name, got, machineclass.Score(c.cpus, c.mem, c.lowPower), c.want)
		}
	}
}

func TestOSVersionMajorMinor(t *testing.T) {
	cases := map[string]string{
		"14.5.1": "14.5", "10.0.22631": "10.0", "6.8.0-45-generic": "6.8", "22.04": "22.04", "13": "13.0",
		"": "", "rolling": "", "40": "40.0", ".5": "", ".1.2": "",
	}
	cases["\t15.2\n"] = "15.2" // surrounding whitespace is trimmed
	for in, want := range cases {
		if got := machineclass.OSVersionMajorMinor(in); got != want {
			t.Errorf("OSVersionMajorMinor(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestRefreshAndEngine(t *testing.T) {
	for hz, want := range map[float64]string{
		30: "r60", 60: "r60", 75: "r60", 90: "r90-120", 120: "r90-120", 144: "r144+", 240: "r144+",
	} {
		if got := machineclass.RefreshClass(hz); got != want {
			t.Errorf("RefreshClass(%v) = %s, want %s", hz, got, want)
		}
	}
	if machineclass.WebviewEngine("darwin") != "wkwebview" || machineclass.WebviewEngine("windows") != "webview2" ||
		machineclass.WebviewEngine("linux") != "webkitgtk" {
		t.Error("WebviewEngine wrong")
	}
}

func TestParsers(t *testing.T) {
	mi := "MemTotal:       16318412 kB\nMemFree:         1234 kB\n"
	if b, ok := machineclass.ParseMeminfo(mi); !ok || b != 16318412*1024 {
		t.Errorf("parseMeminfo = %d %v", b, ok)
	}
	if _, ok := machineclass.ParseMeminfo("garbage"); ok {
		t.Error("parsed garbage")
	}
	if _, ok := machineclass.ParseMeminfo("MemTotal: x kB"); ok {
		t.Error("parsed bad number")
	}
	osr := "NAME=\"Ubuntu\"\nVERSION_ID=\"24.04\"\nID=ubuntu\n"
	if v := machineclass.ParseOSRelease(osr); v != "24.04" {
		t.Errorf("parseOSRelease = %q", v)
	}
}

// TestDetectAndAttributes checks that live detection produces values the
// registry accepts.
func TestDetectAndAttributes(t *testing.T) {
	info := machineclass.Detect()
	if info.LogicalCPUs != runtime.NumCPU() || info.OS != runtime.GOOS || info.Arch != runtime.GOARCH {
		t.Errorf("Detect = %+v", info)
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" || runtime.GOOS == "windows" {
		if info.TotalMemBytes == 0 {
			t.Error("memory not detected")
		}
	}
	t.Logf("detected: %+v cpu=%s mem=%s tier=%s", info, info.CPUClass(), info.MemClass(), info.PerfTier())

	reg, err := registry.Parse(registry.StarterYAML)
	if err != nil {
		t.Fatal(err)
	}
	pol := reg.Policy()
	for _, kv := range info.Attributes() {
		k := string(kv.Key)
		if !pol.Allowed(registry.SignalResource, "", k) {
			t.Errorf("resource key %s not allowed by the registry", k)
		}
		a, _ := pol.Attribute(k)
		if !a.AllowsValue(kv.Value.AsString()) {
			if k == machineclass.KeyHostArch || k == machineclass.KeyOSType {
				t.Logf("platform %s=%s is outside the registry enum (fine on exotic CI)", k, kv.Value.AsString())
				continue
			}
			t.Errorf("value %s=%s not in registry enum", k, kv.Value.AsString())
		}
	}
	checkProducibleValuesDeclared(t, pol)
}

// checkProducibleValuesDeclared checks that every enum value the package can
// produce is declared in the registry.
func checkProducibleValuesDeclared(t *testing.T, pol *registry.Policy) {
	t.Helper()
	for _, want := range []struct {
		key  string
		vals []string
	}{
		{machineclass.KeyCPUClass, []string{
			machineclass.CPUClass(1), machineclass.CPUClass(4), machineclass.CPUClass(8),
			machineclass.CPUClass(16), machineclass.CPUClass(64),
		}},
		{machineclass.KeyMemClass, []string{
			machineclass.MemClass(0), machineclass.MemClass(8 * gib), machineclass.MemClass(16 * gib),
			machineclass.MemClass(32 * gib), machineclass.MemClass(64 * gib),
		}},
		{machineclass.KeyPerfTier, []string{"low", "mid", "high"}},
		{machineclass.KeyRefreshClass, []string{
			machineclass.RefreshClass(60), machineclass.RefreshClass(120), machineclass.RefreshClass(144),
		}},
	} {
		a, _ := pol.Attribute(want.key)
		for _, v := range want.vals {
			if !a.AllowsValue(v) {
				t.Errorf("%s value %s not declared", want.key, v)
			}
		}
	}
}
