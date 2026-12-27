package crash

import (
	"regexp"
	"strconv"
	"strings"
)

// Frame is one stack frame. File is the base name only: directories reveal
// user names and checkout locations.
type Frame struct {
	Function string `json:"function"`
	File     string `json:"file,omitempty"`
	Line     int    `json:"line,omitempty"`
	InApp    bool   `json:"in_app"`
}

// Goroutine is a parsed goroutine trace.
type Goroutine struct {
	ID        int     `json:"id"`
	State     string  `json:"state"`
	Frames    []Frame `json:"frames"`
	CreatedBy *Frame  `json:"created_by,omitempty"`
	Elided    bool    `json:"elided,omitempty"`
}

// Parsed is Go crash text split into its parts (before scrubbing).
type Parsed struct {
	Kind       string // panic | fatal | signal | unknown
	Message    string // panic value or fatal error text, first lines only
	Signal     string // "[signal SIGSEGV: ...]" detail, if any
	Goroutines []Goroutine
	Crashed    int // index into Goroutines, -1 if none
	// Inferred is true when Kind was inferred from the stack because the
	// header was missing (see the package note on fatal errors).
	Inferred bool
}

var (
	// Since Go 1.27 the header of a goroutine with pprof labels states them between the state and the colon.
	reGoroutine = regexp.MustCompile(`^goroutine (\d+)(?: gp=\S+)?(?: m=\S+)?(?: mp=\S+)? \[([^\]]*)\](?: \{.*\})?:\s*$`)
	reSigLine   = regexp.MustCompile(`^SIG[A-Z0-9]+: `)
	reFileLine  = regexp.MustCompile(`^\s+(.+?):(\d+)(?: \+0x[0-9a-f]+)?(?: fp=.*)?$`)
)

// maxMessageLen bounds the stored message.
const maxMessageLen = 1024

// maxFrames bounds the frames kept per goroutine.
const maxFrames = 64

// Parse splits Go crash output into a Parsed value. It never fails: unknown
// text yields Kind "unknown" and whatever goroutines it can find.
func Parse(text string, inApp func(function string) bool) Parsed {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	p := Parsed{Kind: KindUnknown, Crashed: -1}

	// Header: everything before the first goroutine or "runtime stack:".
	i := 0
	for ; i < len(lines); i++ {
		if reGoroutine.MatchString(lines[i]) || lines[i] == runtimeStack {
			break
		}
	}
	p.Kind, p.Message, p.Signal = parseHeader(lines[:i])

	gp := goroutineParser{lines: lines, inApp: inApp}
	p.Goroutines = gp.parse(i)

	for idx, g := range p.Goroutines {
		if g.ID >= 0 {
			p.Crashed = idx
			break
		}
	}
	// Go (checked on 1.27.5) prints "fatal error: <msg>" before it marks the
	// thread as dying, so the SetCrashOutput copy starts at the goroutine
	// trace and the message only reaches stderr. Recognise fatal errors by
	// the runtime function that threw.
	if p.Kind == KindUnknown && p.Crashed >= 0 && len(p.Goroutines[p.Crashed].Frames) > 0 {
		if isFatalFunc(p.Goroutines[p.Crashed].Frames[0].Function) {
			p.Kind, p.Inferred = KindFatal, true
		}
	}
	return p
}

// runtimeStack is the line that starts the runtime's own (system) stack.
const runtimeStack = "runtime stack:"

// goroutineParser collects goroutine blocks from traceback lines.
type goroutineParser struct {
	lines []string
	inApp func(string) bool
	out   []Goroutine
	cur   *Goroutine
}

func (g *goroutineParser) flush() {
	if g.cur != nil {
		g.out = append(g.out, *g.cur)
		g.cur = nil
	}
}

// parse reads goroutine blocks starting at line i.
func (g *goroutineParser) parse(i int) []Goroutine {
	for ; i < len(g.lines); i++ {
		l := g.lines[i]
		if m := reGoroutine.FindStringSubmatch(l); m != nil {
			g.flush()
			id, _ := strconv.Atoi(m[1])
			g.cur = &Goroutine{ID: id, State: m[2]}
			continue
		}
		switch {
		case l == runtimeStack:
			g.flush()
			g.cur = &Goroutine{ID: -1, State: "runtime stack"}
		case strings.TrimSpace(l) == "":
			g.flush()
		case g.cur == nil:
		case strings.HasPrefix(l, "..."):
			g.cur.Elided = true
		case strings.HasPrefix(l, "\t") || strings.HasPrefix(l, "    "):
			// a file line without a function line (should not happen)
		default:
			if g.frame(l, i) {
				i++ // the file line was consumed too
			}
		}
	}
	g.flush()
	return g.out
}

// frame records the function line l (at index i), with its file line if the
// next line is one. It reports whether the file line was used.
func (g *goroutineParser) frame(l string, i int) bool {
	fr := Frame{}
	fn, created := strings.CutPrefix(l, "created by ")
	if created {
		if j := strings.Index(fn, " in goroutine "); j >= 0 {
			fn = fn[:j]
		}
	}
	fr.Function = stripArgs(fn)
	usedNext := false
	if i+1 < len(g.lines) && strings.HasPrefix(g.lines[i+1], "\t") {
		if m := reFileLine.FindStringSubmatch(g.lines[i+1]); m != nil {
			fr.File = baseName(m[1])
			fr.Line, _ = strconv.Atoi(m[2])
			usedNext = true
		}
	}
	if g.inApp != nil {
		fr.InApp = g.inApp(fr.Function)
	}
	switch {
	case created:
		g.cur.CreatedBy = &fr
	case len(g.cur.Frames) < maxFrames:
		g.cur.Frames = append(g.cur.Frames, fr)
	default:
		g.cur.Elided = true
	}
	return usedNext
}

// isFatalFunc reports whether fn is one of the runtime's throw entry points
// (runtime.throw, runtime.fatal, internal/runtime/maps.fatal, sync.fatal, ...).
func isFatalFunc(fn string) bool {
	pkg := PackagePath(fn)
	name := strings.TrimPrefix(fn, pkg+".")
	if pkg != "runtime" && !strings.HasPrefix(pkg, "internal/") && pkg != "sync" {
		return false
	}
	switch name {
	case "throw", "fatal", "fatalthrow", "fatalpanic":
		return true
	}
	return false
}

// parseHeader returns the kind, message and signal detail from the lines
// before the first goroutine. The runtime prints continuation lines of a
// multi-line panic value with a leading tab (a blank line inside the value is
// a lone tab); the message ends at the first truly empty line.
func parseHeader(lines []string) (string, string, string) {
	kind, sig := KindUnknown, ""
	var msgLines []string
	started := false
	for _, l := range lines {
		t := strings.TrimRight(l, " \t")
		switch {
		case !started && strings.HasPrefix(l, "panic: "): // panic("") prints "panic: "
			kind, started = KindPanic, true
			msgLines = append(msgLines, strings.TrimSpace(strings.TrimPrefix(l, "panic: ")))
		case !started && strings.HasPrefix(l, "fatal error: "):
			kind, started = KindFatal, true
			msgLines = append(msgLines, strings.TrimSpace(strings.TrimPrefix(l, "fatal error: ")))
		case !started && reSigLine.MatchString(t):
			kind, started = KindSignal, true
			msgLines = append(msgLines, t)
		case strings.HasPrefix(t, "[signal "):
			sig = t
		case started && t == "" && !strings.HasPrefix(l, "\t"):
			started = false // the message ends at the first empty line
			if len(msgLines) > 0 {
				msgLines = append(msgLines, "")
			}
		case started:
			msgLines = append(msgLines, strings.TrimSpace(t))
		}
	}
	msg := strings.TrimSpace(strings.Join(msgLines, "\n"))
	if len(msg) > maxMessageLen {
		msg = msg[:maxMessageLen]
	}
	return kind, msg, sig
}

// stripArgs removes the trailing argument list "(...)" from a traceback
// function line, keeping receiver parens: "main.(*T).M(0x1, {...})" -> "main.(*T).M".
func stripArgs(s string) string {
	s = strings.TrimSpace(s)
	if !strings.HasSuffix(s, ")") {
		return s
	}
	depth := 0
	for i := len(s) - 1; i >= 0; i-- {
		switch s[i] {
		case ')':
			depth++
		case '(':
			depth--
			if depth == 0 {
				if i == 0 {
					return s
				}
				return s[:i]
			}
		}
	}
	return s
}

func baseName(p string) string {
	if i := strings.LastIndexAny(p, `/\`); i >= 0 {
		return p[i+1:]
	}
	return p
}

// PackagePath returns the import path of a traceback function name:
// "github.com/x/y/pkg.(*T).M" -> "github.com/x/y/pkg", "main.main.func1" -> "main".
func PackagePath(fn string) string {
	slash := strings.LastIndex(fn, "/")
	dot := strings.Index(fn[slash+1:], ".")
	if dot < 0 {
		return fn
	}
	return fn[:slash+1+dot]
}

// DefaultInApp treats package main and Omniview's own modules as in-app.
func DefaultInApp(fn string) bool { return InAppPrefixes("main", "github.com/omniviewdev/")(fn) }

// InAppPrefixes returns an in-app predicate: a frame is in-app when its
// package path equals or starts with one of the prefixes. Use "main" for the
// main package.
func InAppPrefixes(prefixes ...string) func(string) bool {
	return func(fn string) bool {
		pkg := PackagePath(fn)
		for _, p := range prefixes {
			if pkg == p || (strings.HasSuffix(p, "/") && strings.HasPrefix(pkg, p)) || strings.HasPrefix(pkg, p+"/") {
				return true
			}
		}
		return false
	}
}
