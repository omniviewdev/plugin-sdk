package plugincheck

import (
	"context"
	"encoding/json"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
)

var (
	// compilerLine is a line of the compiler or of vet: path:line:column: message.
	compilerLine = regexp.MustCompile(`^(?:vet: )?(\S.*?\.(?:go|mod|c|h|s)):(\d+)(?::\d+)?: (.+)$`)
	// testLine is where a test said that it failed: file_test.go:line: message.
	testLine = regexp.MustCompile(`^\s*([\w.\-]+_test\.go):(\d+): (.*)$`)
	// stackLine is a frame of a panic.
	stackLine = regexp.MustCompile(`^\s+(\S+_test\.go):(\d+)`)
	// offline is what the go command says when it cannot reach a module.
	offline = regexp.MustCompile(`dial tcp|no such host|i/o timeout|connection refused|TLS handshake timeout`)
)

// goEnv is what the go command of a check has besides the author's environment: the app builds a linked folder with no
// workspace file.
func goEnv() []string { return []string{"GOWORK=off"} }

// shownWords bounds, with shownLines, what is taken of a failure that is told below its line.
const shownWords = 10

// runGo runs the go command. What it builds in is the check's own folder, which goes also when go is killed.
func (c *checker) runGo(ctx context.Context, args ...string) result {
	// A vendor folder is built from as go does by itself; otherwise go.mod is not to be written, whatever GOFLAGS says.
	if !c.exists("vendor/modules.txt") {
		args = append([]string{args[0], "-mod=readonly"}, args[1:]...)
	}
	return c.run(ctx, c.dir, append(goEnv(), "GOTMPDIR="+c.goTemp), "go", args...)
}

// checkGo builds what the app builds and runs vet and the tests of the plugin's packages.
func (c *checker) checkGo(ctx context.Context) outcome {
	backend := c.meta != nil && c.meta.HasBackendCapabilities()
	// A backend with no main package is said by the manifest stage; a build could only say it again.
	main := c.hasMain()
	if !c.exists("go.mod") {
		switch {
		case backend && main:
			c.fail(StageGo, RuleGoBuild, "go.mod", 0, "There is no go.mod for the backend that plugin.yaml declares.")
			return ran
		case c.exists("pkg"):
			c.fail(StageGo, RuleGoBuild, "go.mod", 0, "There is a pkg/ folder and no go.mod to build it with.")
			return ran
		}
		return nothing("there is no Go code")
	}

	packages, folders, said, listed := c.goPackages(ctx)
	if !listed {
		return said
	}
	// go list leaves out a package that is for another system or in a module of its own: the build says why.
	if main {
		binaries, built := c.buildBackend(ctx)
		if binaries == "" {
			// vet and test would only say the same again.
			return built
		}
		c.binaries = binaries
	}
	if len(packages) == 0 {
		if !main {
			return ran
		}
		// What go list leaves out, such as an ignored folder, go build has just built.
		packages = []string{"./pkg"}
	}
	return c.vetAndTest(ctx, packages, folders)
}

// goPackages are the packages of the plugin with their folders. When they cannot be listed, the outcome says why.
func (c *checker) goPackages(ctx context.Context) ([]string, map[string]string, outcome, bool) {
	listed := c.runGo(ctx, "list", "-e", "-f", "{{.ImportPath}}|{{.Dir}}", "./...")
	if why := listed.could("go", c.opts.timeout()); why != "" {
		return nil, nil, couldNot(why), false
	}
	// A module below node_modules is a package of an npm dependency, not of the plugin.
	folders := map[string]string{}
	var packages []string
	for line := range strings.Lines(listed.stdout) {
		path, dir, ok := strings.Cut(strings.TrimSpace(line), "|")
		if ok && !slices.Contains(strings.Split(c.path(c.dir, dir), "/"), "node_modules") {
			folders[path], packages = c.path(c.dir, dir), append(packages, path)
		}
	}
	if !listed.ok() {
		return nil, nil, c.goFailed(RuleGoBuild, "go list", listed, c.compilerFindings(RuleGoBuild, listed.stderr)), false
	}
	return packages, folders, ran, true
}

// buildBackend builds what the app builds, and gives the folder that pack reads it from; empty when it did not build.
func (c *checker) buildBackend(ctx context.Context) (string, outcome) {
	binaries := filepath.Join(c.temp, "binaries")
	name := "plugin"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	built := c.runGo(ctx, "build", "-o",
		filepath.Join(binaries, runtime.GOOS+"_"+runtime.GOARCH, name), "./pkg")
	if why := built.could("go", c.opts.timeout()); why != "" {
		return "", couldNot(why)
	}
	if !built.ok() {
		return "", c.goFailed(RuleGoBuild, "go build ./pkg", built, c.compilerFindings(RuleGoBuild, built.stderr))
	}
	return binaries, ran
}

func (c *checker) vetAndTest(ctx context.Context, packages []string, folders map[string]string) outcome {
	vetted := c.runGo(ctx, append([]string{"vet"}, packages...)...)
	if why := vetted.could("go", c.opts.timeout()); why != "" {
		return couldNot(why)
	}
	said := ran
	if !vetted.ok() {
		said = c.goFailed(RuleGoVet, "go vet", vetted, c.compilerFindings(RuleGoVet, vetted.stderr))
	}
	// Tests read what the UI build wrote, such as the manifest of its contributions.
	select {
	case <-c.bundled:
	case <-ctx.Done():
	}
	tested := c.runGo(ctx, append([]string{"test", "-json"}, packages...)...)
	if why := tested.could("go", c.opts.timeout()); why != "" {
		return couldNot(why)
	}
	if !tested.ok() {
		if blocked := c.goFailed(RuleGoTest, "go test", tested, c.testFindings(tested, folders)); blocked.blocked {
			return blocked
		}
	}
	return said
}

// goFailed is the outcome of a go command that did not succeed: its understood lines, or, when there are none, what it
// wrote last. A failure for want of a network says nothing about the plugin.
func (c *checker) goFailed(rule, command string, r result, understood int) outcome {
	if offline.MatchString(r.stderr) && understood == 0 {
		return couldNot("the modules cannot be downloaded")
	}
	if understood == 0 {
		c.fail(StageGo, rule, "", 0, command+" failed; it ends:\n"+c.relative(r.tail()))
	}
	return ran
}

// compilerFindings adds a finding for each line that names a place, and counts them.
func (c *checker) compilerFindings(rule, output string) int {
	n := 0
	for line := range strings.Lines(output) {
		at := compilerLine.FindStringSubmatch(strings.TrimRight(line, "\r\n"))
		if at == nil {
			continue
		}
		number, _ := strconv.Atoi(at[2])
		n++
		if c.full(StageGo) {
			break
		}
		c.fail(StageGo, rule, c.path(c.dir, at[1]), number, c.relative(at[3]))
	}
	return n
}

// testEvent is a line of go test -json.
type testEvent struct {
	Action      string `json:"Action"`
	Package     string `json:"Package"`
	Test        string `json:"Test"`
	Output      string `json:"Output"`
	ImportPath  string `json:"ImportPath"`
	FailedBuild string `json:"FailedBuild"`
	// OutputType is "error" or "error-continue" for what a test reported as an error, since Go 1.27.
	OutputType string `json:"OutputType"`
}

// testLineOf is a line of the output of one test.
type testLineOf struct {
	text    string
	failure bool
}

// parentsOf are the tests that the subtest of that name is part of.
func parentsOf(name string) []string {
	var parents []string
	for i := range len(name) {
		if name[i] == '/' {
			parents = append(parents, name[:i])
		}
	}
	return parents
}

// testFindings adds a finding for each test that failed, and for each package whose tests failed without one.
func (c *checker) testFindings(r result, folders map[string]string) int {
	type test struct{ pkg, name string }
	output := map[test][]testLineOf{}
	var failed []test
	var packages []test
	n := 0
	for line := range strings.Lines(r.stdout) {
		var event testEvent
		if json.Unmarshal([]byte(line), &event) != nil {
			continue
		}
		key := test{event.Package, event.Test}
		switch event.Action {
		case "output":
			output[key] = append(output[key], testLineOf{
				text: strings.TrimRight(event.Output, "\r\n"), failure: strings.HasPrefix(event.OutputType, "error"),
			})
		case "build-output":
			n += c.compilerFindings(RuleGoTest, event.Output)
		case "fail":
			if event.Test != "" {
				failed = append(failed, key)
			} else if event.FailedBuild == "" {
				packages = append(packages, key)
			}
		}
	}
	explained, parents := map[string]bool{}, map[test]bool{}
	for _, f := range failed {
		explained[f.pkg] = true
		for _, name := range parentsOf(f.name) {
			parents[test{f.pkg, name}] = true
		}
	}
	for _, f := range failed {
		// A test with a failed subtest says nothing of its own.
		if parents[f] {
			continue
		}
		if c.full(StageGo) {
			n++
			break
		}
		file, line, message := c.testFailure(folders[f.pkg], output[f])
		c.fail(StageGo, RuleGoTest, file, line, f.name+": "+message)
		n++
	}
	for _, p := range packages {
		if !explained[p.pkg] {
			c.packageFailed(p.pkg, folders[p.pkg], output[p])
			n++
		}
	}
	// Compiler errors of a test build may stand on standard error.
	return n + c.compilerFindings(RuleGoTest, r.stderr)
}

// packageFailed adds what a package's tests wrote last, when they failed and no test did.
func (c *checker) packageFailed(pkg, folder string, output []testLineOf) {
	var lines []string
	for _, line := range output[max(0, len(output)-shownLines):] {
		lines = append(lines, line.text)
	}
	c.fail(StageGo, RuleGoTest, folder, 0, "The tests of "+pkg+" failed; they end:\n"+
		c.relative(strings.Join(lines, "\n")))
}

// testFailure is where and why a test failed. Go 1.27 marks the lines that are errors: the first of them says why.
// With no mark, a line of a log cannot be told from one of an error, so all that the test reported is shown, at its
// last line.
func (c *checker) testFailure(folder string, output []testLineOf) (string, int, string) {
	base := filepath.Join(c.dir, filepath.FromSlash(folder))
	var reported []int
	first := -1
	for i, line := range output {
		if testLine.MatchString(line.text) {
			reported = append(reported, i)
			if first < 0 && line.failure {
				first = i
			}
		}
	}
	panicked := slices.IndexFunc(output, func(l testLineOf) bool { return strings.HasPrefix(l.text, "panic:") })
	place := func(i int) (string, int) {
		at := testLine.FindStringSubmatch(output[i].text)
		number, _ := strconv.Atoi(at[2])
		return c.path(base, at[1]), number
	}
	switch {
	case first >= 0:
		file, number := place(first)
		return file, number, c.relative(said(output, first))
	case panicked < 0 && len(reported) == 1:
		file, number := place(reported[0])
		return file, number, c.relative(said(output, reported[0]))
	case panicked < 0 && len(reported) > 1:
		lines := make([]string, 0, len(reported))
		for _, i := range reported[max(0, len(reported)-shownLines):] {
			at := testLine.FindStringSubmatch(output[i].text)
			lines = append(lines, at[1]+":"+at[2]+": "+said(output, i))
		}
		file, number := place(reported[len(reported)-1])
		return file, number, c.relative(strings.Join(lines, "\n"))
	}
	message := "the test failed"
	if panicked >= 0 {
		message = output[panicked].text
	}
	for _, line := range output {
		if at := stackLine.FindStringSubmatch(line.text); at != nil {
			number, _ := strconv.Atoi(at[2])
			return c.path(base, at[1]), number, message
		}
	}
	return folder, 0, message
}

// said is what the line at i of a test's output reports. With nothing on the line itself, as testify writes its
// failures, it is what stands below, without the trace.
func said(output []testLineOf, i int) string {
	at := testLine.FindStringSubmatch(output[i].text)
	if text := strings.TrimSpace(at[3]); text != "" {
		return text
	}
	indent := len(output[i].text) - len(strings.TrimLeft(output[i].text, " "))
	var words []string
	traced := false
	for _, line := range output[i+1:] {
		below := strings.TrimLeft(line.text, " ")
		// A line that is not indented further is the next thing that the test or Go says.
		if len(line.text)-len(below) <= indent || len(words) >= shownLines*shownWords {
			break
		}
		label := strings.TrimSpace(below)
		switch {
		case strings.HasPrefix(label, "Error Trace:"):
			traced = true
			continue
		case strings.HasPrefix(label, "Test:"):
			continue
		case strings.HasPrefix(label, "Error:"):
			traced = false
		}
		if !traced {
			words = append(words, strings.Fields(label)...)
		}
	}
	return strings.Join(words, " ")
}
