package crash

import (
	"strconv"
	"strings"
	"testing"
)

func TestStripArgs(t *testing.T) {
	cases := map[string]string{
		"main.main()": "main.main",
		"main.(*T).M(0xc000010000, {0x4b5d3e?, 0x0?})": "main.(*T).M",
		"panic({0x49e8a0?, 0x4f4f60?})":                "panic",
		"main.loadConfig(...)":                         "main.loadConfig",
		"main.G[...](...)":                             "main.G[...]",
		"github.com/x/y.(*Ctl).Run.func1()":            "github.com/x/y.(*Ctl).Run.func1",
		"runtime.goexit":                               "runtime.goexit",
		"(weird)":                                      "(weird)",
		"main.f(0x1, (0x2))":                           "main.f",
	}
	for in, want := range cases {
		if got := stripArgs(in); got != want {
			t.Errorf("stripArgs(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestPackagePathAndInApp(t *testing.T) {
	cases := map[string]string{
		"main.main.func1":                         "main",
		"runtime.gopark":                          "runtime",
		"internal/runtime/maps.fatal":             "internal/runtime/maps",
		"github.com/omniviewdev/sdk/pkg.(*T).M":   "github.com/omniviewdev/sdk/pkg",
		"go.opentelemetry.io/otel/sdk/trace.(*x)": "go.opentelemetry.io/otel/sdk/trace",
		"noDot": "noDot",
	}
	for fn, want := range cases {
		if got := PackagePath(fn); got != want {
			t.Errorf("PackagePath(%q) = %q, want %q", fn, got, want)
		}
	}
	in := map[string]bool{
		"main.main":                             true,
		"github.com/omniviewdev/sdk/pkg.(*T).M": true,
		"runtime.gopark":                        false,
		"go.opentelemetry.io/otel.F":            false,
		"mainframe.X":                           false,
	}
	for fn, want := range in {
		if got := DefaultInApp(fn); got != want {
			t.Errorf("DefaultInApp(%q) = %v", fn, got)
		}
	}
	custom := InAppPrefixes("github.com/acme/plugin")
	if !custom("github.com/acme/plugin/pkg.F") || !custom("github.com/acme/plugin.F") ||
		custom("github.com/acme/pluginx.F") {
		t.Error("InAppPrefixes boundary handling")
	}
}

func TestNormalizeFunction(t *testing.T) {
	cases := map[string]string{
		"main.main.func3":        "main.main.func",
		"main.(*T).Run.func12.1": "main.(*T).Run.func.1",
		"main.main.gowrap2":      "main.main.gowrap",
		"main.f.deferwrap1":      "main.f.deferwrap",
		"main.function1":         "main.function1",
	}
	for in, want := range cases {
		if got := NormalizeFunction(in); got != want {
			t.Errorf("NormalizeFunction(%q) = %q, want %q", in, got, want)
		}
	}
}

const systemTraceback = "panic: outer [recovered, repanicked]\n" +
	"\tpanic: inner\n" +
	"\n" +
	"goroutine 1 gp=0xc000002380 m=0 mp=0x5a1e40 [running, locked to thread]:\r\n" +
	"panic({0x4a, 0x4b})\r\n" +
	"\t/usr/local/go/src/runtime/panic.go:791 +0x132 fp=0xc000068f10 sp=0xc000068e60 pc=0x43a7d2\r\n" +
	"main.main()\r\n" +
	"\tC:/Users/bob/go/src/app/main.go:12 +0x1d fp=0xc000068f50 sp=0xc000068f20 pc=0x46e51d\r\n" +
	"...additional frames elided...\r\n" +
	"\r\n" +
	"goroutine 2 gp=0xc000002e00 m=nil [force gc (idle)]:\r\n" +
	"runtime.gopark(0x0?, 0x0?)\r\n" +
	"\t/usr/local/go/src/runtime/proc.go:435 +0xce\r\n"

const fakePanic = "panic: boom\n\ngoroutine 1 [running]:\nmain.main()\n\t/home/u/x/main.go:5 +0x1d\n"

func TestParseSystemTraceback(t *testing.T) {
	p := Parse(systemTraceback, DefaultInApp)
	if p.Kind != KindPanic || p.Message != "outer [recovered, repanicked]\npanic: inner" {
		t.Errorf("kind %q message %q", p.Kind, p.Message)
	}
	if len(p.Goroutines) != 2 || p.Crashed != 0 {
		t.Fatalf("goroutines %+v", p.Goroutines)
	}
	g := p.Goroutines[0]
	if g.State != "running, locked to thread" || !g.Elided || len(g.Frames) != 2 {
		t.Errorf("goroutine %+v", g)
	}
	if f := g.Frames[1]; f.Function != "main.main" || f.File != "main.go" || f.Line != 12 || !f.InApp {
		t.Errorf("frame %+v", f)
	}
	if p.Goroutines[1].State != "force gc (idle)" {
		t.Errorf("state %q", p.Goroutines[1].State)
	}
}

func TestParseRuntimeStackAndSignal(t *testing.T) {
	text := "SIGSEGV: segmentation violation\n" +
		"PC=0x7f0 m=0 sigcode=1\n" +
		"signal arrived during cgo execution\n" +
		"\n" +
		"runtime stack:\n" +
		"runtime.throw({0x1, 0x2})\n" +
		"\t/go/src/runtime/panic.go:1 +0x1\n" +
		"\n" +
		"goroutine 7 [syscall]:\n" +
		"runtime.cgocall(0x1, 0x2)\n" +
		"\t/go/src/runtime/cgocall.go:1 +0x1\n" +
		"main._Cfunc_crash()\n" +
		"\t_cgo_gotypes.go:40 +0x1\n"
	p := Parse(text, DefaultInApp)
	if p.Kind != KindSignal || !strings.HasPrefix(p.Message, "SIGSEGV: segmentation violation") {
		t.Errorf("kind %q message %q", p.Kind, p.Message)
	}
	if len(p.Goroutines) != 2 || p.Goroutines[0].ID != -1 || p.Crashed != 1 {
		t.Fatalf("goroutines %+v crashed %d", p.Goroutines, p.Crashed)
	}
	if fp := fingerprintFrames(p.Goroutines[1].Frames, 5); len(fp) != 1 || fp[0] != "main._Cfunc_crash" {
		t.Errorf("fingerprint frames %v", fp)
	}
}

func TestParseGarbage(t *testing.T) {
	for _, in := range []string{"", "hello\nworld", "goroutine x [y]:", "\n\n\t/a.go:1\n"} {
		p := Parse(in, nil)
		if p.Kind != KindUnknown {
			t.Errorf("Parse(%q) kind %s", in, p.Kind)
		}
	}
}

func TestFingerprintFallbacks(t *testing.T) {
	frames := []Frame{{Function: "runtime.gopark"}, {Function: "internal/poll.wait"}, {Function: "net.(*conn).Read"}}
	if got := fingerprintFrames(frames, 5); len(got) != 1 || got[0] != "net.(*conn).Read" {
		t.Errorf("non-runtime fallback %v", got)
	}
	if got := fingerprintFrames(frames[:2], 5); len(got) != 2 {
		t.Errorf("any-frame fallback %v", got)
	}
	a := fingerprint("omniview", KindPanic, "", []string{"main.f"})
	same := fingerprint("omniview", KindPanic, "", []string{"main.f"})
	other := fingerprint("omniview.plugin.k8s", KindPanic, "", []string{"main.f"})
	if a != same || a == other || len(a) != 16 {
		t.Error("fingerprint not deterministic or not service-scoped")
	}
}

func FuzzParse(f *testing.F) {
	f.Add(systemTraceback)
	f.Add(fakePanic)
	f.Add("fatal error: x\n\ngoroutine 1 [running]:\nmain.f(\n\t:\n")
	f.Fuzz(func(t *testing.T, s string) {
		p := Parse(s, DefaultInApp)
		_ = fingerprintFrames(nil, 5)
		if p.Crashed >= len(p.Goroutines) {
			t.Fatal("crashed index out of range")
		}
	})
}

func TestParseHeaderPanicMessages(t *testing.T) {
	cases := []struct {
		name, text, kind, msg string
	}{
		{"empty panic", "panic: \n\ngoroutine 1 [running]:\nmain.main()\n\t/x/main.go:7 +0x25\n", KindPanic, ""},
		{"blank line inside the value",
			"panic: first\n\t\n\tsecond\n\tthird\n\ngoroutine 1 [running]:\nmain.main()\n\t/x/main.go:9 +0x25\n",
			KindPanic, "first\n\nsecond\nthird"},
		{"simple", "panic: boom\n\ngoroutine 1 [running]:\n", KindPanic, "boom"},
	}
	for _, c := range cases {
		p := Parse(c.text, DefaultInApp)
		if p.Kind != c.kind || p.Message != c.msg {
			t.Errorf("%s: kind %q message %q, want %q %q", c.name, p.Kind, p.Message, c.kind, c.msg)
		}
	}
}

func TestPIDRange(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("pids beyond 32 bits do not fit an int here")
	}
	big := int64(1) << 32
	if pidAlive(int(big)) {
		t.Error("a pid beyond the native range counted as alive")
	}
}

// Printed by a Go 1.27.4 program built with -trimpath: the goroutine that panics, and one it started, have pprof
// labels.
const labelledDump = `panic: crash while profiling

goroutine 1 [running] {handler: apply, "resource type": "apps::v1::Deployment [x] {y}:"}:
main.apply(...)
	lbl/main.go:12
main.main()
	lbl/main.go:21 +0xd8

goroutine 5 [sleep]:
time.Sleep(0x34630b8a000)
	runtime/time.go:368 +0x150
main.wait()
	lbl/main.go:10 +0x28
created by main.main in goroutine 1
	lbl/main.go:16 +0x34

goroutine 6 [sleep] {handler: apply, "resource type": "apps::v1::Deployment [x] {y}:"}:
time.Sleep(0x34630b8a000)
	runtime/time.go:368 +0x150
main.wait()
	lbl/main.go:10 +0x28
created by main.main in goroutine 1
	lbl/main.go:19 +0xb4
`

// A crash while profiling names the goroutine that crashed, not the first one that has no labels.
func TestAGoroutineHeaderWithLabelsIsRead(t *testing.T) {
	p := Parse(labelledDump, func(string) bool { return true })
	if len(p.Goroutines) != 3 || p.Crashed != 0 {
		t.Fatalf("goroutines = %d, crashed = %d: %#v", len(p.Goroutines), p.Crashed, p.Goroutines)
	}
	crashed, labelled := p.Goroutines[0], p.Goroutines[2]
	if crashed.ID != 1 || crashed.State != "running" || len(crashed.Frames) != 2 {
		t.Fatalf("crashed goroutine: %#v", crashed)
	}
	if crashed.Frames[0].Function != "main.apply" {
		t.Fatalf("crashed in %q", crashed.Frames[0].Function)
	}
	if labelled.ID != 6 || labelled.State != "sleep" {
		t.Fatalf("labelled goroutine: %#v", labelled)
	}
	if p.Kind != KindPanic || p.Message != "crash while profiling" {
		t.Fatalf("header: kind %q, message %q", p.Kind, p.Message)
	}
}
