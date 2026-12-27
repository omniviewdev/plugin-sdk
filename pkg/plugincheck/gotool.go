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

	packages, folders, said := c.goPackages(ctx)
	if packages == nil {
		return said
	}
	if main {
		binaries, built := c.buildBackend(ctx)
		if binaries == "" {
			// vet and test would only say the same again.
			return built
		}
		c.binaries = binaries
	}
	return c.vetAndTest(ctx, packages, folders)
}

// goPackages are the packages of the plugin with their folders. With none, the outcome says why or that there is
// nothing to vet; a plugin with a main package always has one.
func (c *checker) goPackages(ctx context.Context) ([]string, map[string]string, outcome) {
	listed := c.run(ctx, c.dir, goEnv(), "go", "list", "-e", "-f", "{{.ImportPath}}|{{.Dir}}", "./...")
	if why := listed.could("go", c.opts.timeout()); why != "" {
		return nil, nil, couldNot(why)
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
		return nil, nil, c.goFailed(RuleGoBuild, "go list", listed, c.compilerFindings(RuleGoBuild, listed.stderr))
	}
	return packages, folders, ran
}

// buildBackend builds what the app builds, and gives the folder that pack reads it from; empty when it did not build.
func (c *checker) buildBackend(ctx context.Context) (string, outcome) {
	binaries := filepath.Join(c.temp, "binaries")
	name := "plugin"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	built := c.run(ctx, c.dir, goEnv(), "go", "build", "-o",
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
	vetted := c.run(ctx, c.dir, goEnv(), "go", append([]string{"vet"}, packages...)...)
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
	tested := c.run(ctx, c.dir, goEnv(), "go", append([]string{"test", "-json"}, packages...)...)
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
		c.fail(StageGo, rule, c.path(c.dir, at[1]), number, c.relative(at[3]))
		n++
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
}

// testFindings adds a finding for each test that failed, and for each package whose tests failed without one.
func (c *checker) testFindings(r result, folders map[string]string) int {
	type test struct{ pkg, name string }
	output := map[test][]string{}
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
			output[key] = append(output[key], strings.TrimRight(event.Output, "\r\n"))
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
	explained := map[string]bool{}
	for _, f := range failed {
		explained[f.pkg] = true
		// A test with a failed subtest says nothing of its own.
		if slices.ContainsFunc(failed, func(other test) bool {
			return other.pkg == f.pkg && strings.HasPrefix(other.name, f.name+"/")
		}) {
			continue
		}
		file, line, message := c.testFailure(folders[f.pkg], output[f])
		c.fail(StageGo, RuleGoTest, file, line, f.name+": "+message)
		n++
	}
	for _, p := range packages {
		if !explained[p.pkg] {
			lines := output[p]
			c.fail(StageGo, RuleGoTest, folders[p.pkg], 0, "The tests of "+p.pkg+" failed; they end:\n"+
				c.relative(strings.Join(lines[max(0, len(lines)-shownLines):], "\n")))
			n++
		}
	}
	// Compiler errors of a test build may stand on standard error.
	return n + c.compilerFindings(RuleGoTest, r.stderr)
}

// testFailure is where and why a test failed, from its output: the first line it reported, or its panic.
func (c *checker) testFailure(folder string, output []string) (string, int, string) {
	base := filepath.Join(c.dir, filepath.FromSlash(folder))
	for _, line := range output {
		if at := testLine.FindStringSubmatch(line); at != nil {
			number, _ := strconv.Atoi(at[2])
			return c.path(base, at[1]), number, c.relative(at[3])
		}
	}
	message := "the test failed"
	if i := slices.IndexFunc(output, func(l string) bool { return strings.HasPrefix(l, "panic:") }); i >= 0 {
		message = output[i]
	}
	for _, line := range output {
		if at := stackLine.FindStringSubmatch(line); at != nil {
			number, _ := strconv.Atoi(at[2])
			return c.path(base, at[1]), number, message
		}
	}
	return folder, 0, message
}
