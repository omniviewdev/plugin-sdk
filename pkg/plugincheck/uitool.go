package plugincheck

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// The scripts of a UI that a check runs.
const (
	scriptTypecheck = "typecheck"
	scriptTest      = "test"
	scriptBuild     = "build"
)

var (
	// tscPlain and tscPretty are the two forms of an error of the TypeScript compiler.
	tscPlain  = regexp.MustCompile(`^(\S[^(]*)\((\d+),\d+\): error (TS\d+): (.+)$`)
	tscPretty = regexp.MustCompile(`^(\S.*?):(\d+):\d+ - error (TS\d+): (.+)$`)
	// vitestFail heads the report of a failed test, and vitestAt names its line.
	vitestFail = regexp.MustCompile(`^\s*FAIL\s+(?:\|[^|]*\|\s+)?(\S+)(?:\s+>\s+(.+)|\s+\[.*\])?\s*$`)
	vitestAt   = regexp.MustCompile(`^\s*❯ (\S+?):(\d+):\d+`)
	// placed is an error of the build that names a place.
	placed = regexp.MustCompile(`((?:[A-Za-z]:)?[\\/][^:]+?\.(?:ts|tsx|js|jsx|mjs|css|json)):(\d+):\d+:?\s*(.*)$`)
	// unreached is what pnpm says when it cannot reach the registry.
	unreached = regexp.MustCompile(`META_FETCH_FAIL|ERR_PNPM_FETCH|ENOTFOUND|EAI_AGAIN|ECONNREFUSED|ETIMEDOUT|` +
		`Failed to fetch metadata|[Cc]onnection refused|dns error`)
	// runsTypecheck is a build that runs the typecheck script itself.
	runsTypecheck = regexp.MustCompile(`\b(?:pnpm|npm|yarn)\s+(?:run\s+)?typecheck(?:$|[\s&;|])`)
	// admits is a test that asks the host's admission.
	admits = regexp.MustCompile(`\badmit\(`)
)

// uiEnv makes the tools of a UI write plain text and run once.
func uiEnv() []string { return []string{"CI=true", "NO_COLOR=1", "FORCE_COLOR=0"} }

// checkUI installs from the lockfile where the packages are missing or behind, and runs the plugin's own typecheck,
// test and build.
func (c *checker) checkUI(ctx context.Context) outcome {
	manifest, data := c.uiPackage(StageUI)
	if manifest == nil {
		if c.meta != nil && c.meta.HasUICapabilities() && !c.exists("ui/package.json") {
			c.fail(StageUI, RuleUIBuild, "ui/package.json", 0,
				"The manifest declares the ui capability and there is no ui/package.json.")
			return ran
		}
		if c.exists("ui/package.json") {
			return ran // What is wrong with it has been said.
		}
		return nothing("there is no UI")
	}
	c.checkAdmission()
	if done, said := c.install(ctx); !done {
		return said
	}
	return c.runScripts(ctx, manifest, data)
}

// install brings the packages up to the lockfile when they are missing or behind it. When they cannot be, the outcome
// says why.
func (c *checker) install(ctx context.Context) (bool, outcome) {
	if !c.stale() {
		return true, ran
	}
	if !c.locked() {
		// An install would write one: a check writes nothing of the author's.
		return false, notRun("there is no lockfile: run pnpm install in ui/")
	}
	installed := c.run(ctx, filepath.Join(c.dir, "ui"), uiEnv(), "pnpm", "install", "--frozen-lockfile")
	if why := installed.could("pnpm", c.opts.timeout()); why != "" {
		return false, couldNot(why)
	}
	if installed.ok() {
		return true, ran
	}
	if unreached.MatchString(installed.both()) {
		return false, couldNot("the npm registry cannot be reached")
	}
	c.fail(StageUI, RuleUILock, "ui/pnpm-lock.yaml", 0,
		"pnpm install --frozen-lockfile failed; it ends:\n"+c.relative(installed.tail()))
	return false, notRun("the packages are not installed")
}

// runScripts runs the plugin's own typecheck, build and test, in that order: a test may read the built files.
func (c *checker) runScripts(ctx context.Context, manifest *packageJSON, data []byte) outcome {
	build, hasBuild := manifest.Scripts[scriptBuild]
	if !hasBuild && c.meta != nil && c.meta.HasUICapabilities() {
		c.fail(StageUI, RuleUIBuild, "ui/package.json", lineOf(data, `"scripts"`), "package.json has no build script.")
	}
	// A UI that nothing type-checks or tests has not passed either.
	if _, ok := manifest.Scripts[scriptTypecheck]; !ok && !strings.Contains(build, "tsc") &&
		!runsTypecheck.MatchString(build) {
		c.report(StageUI, RuleUIType, contract.SeverityWarning, "ui/package.json", 0,
			"No typecheck script, and the build names none: the types are not checked.")
	}
	if _, ok := manifest.Scripts[scriptTest]; !ok {
		c.report(StageUI, RuleUITest, contract.SeverityWarning, "ui/package.json", 0,
			"package.json has no test script.")
	}
	for _, script := range []string{scriptTypecheck, scriptBuild, scriptTest} {
		if script == scriptTest {
			c.doneBundling()
		}
		if _, ok := manifest.Scripts[script]; !ok || script == scriptTypecheck && runsTypecheck.MatchString(build) {
			continue
		}
		start := time.Now()
		said := c.run(ctx, filepath.Join(c.dir, "ui"), uiEnv(), "pnpm", "run", script)
		if why := said.could("pnpm run "+script, c.opts.timeout()); why != "" {
			return couldNot(why)
		}
		switch {
		case !said.ok():
		case script != scriptBuild:
			continue
		case c.meta != nil && c.meta.HasUICapabilities() && !c.builtSince(start):
			c.fail(StageUI, RuleUIBuild, "ui/dist/ui-facts.json", 0,
				"The build ended well and wrote no new dist/ui-facts.json: what is there is of an earlier build.")
			continue
		default:
			c.uiBuilt, c.builtAt = true, start
			continue
		}
		c.scriptFailed(script, said)
	}
	return ran
}

// workspace is the folder that pnpm installs from in ui/, as a path from the plugin's folder: the nearest one upwards
// that has a pnpm-workspace.yaml, however far up, else ui/ itself.
func (c *checker) workspace() string {
	for dir := filepath.Join(c.dir, "ui"); ; dir = filepath.Dir(dir) {
		if info, err := os.Stat(filepath.Join(dir, "pnpm-workspace.yaml")); err == nil && info.Mode().IsRegular() {
			return dir
		}
		if filepath.Dir(dir) == dir {
			return filepath.Join(c.dir, "ui")
		}
	}
}

// lockfiles are where the lockfile of the UI can be: at the workspace's root, or beside the manifest.
func (c *checker) lockfiles() []string {
	return []string{
		filepath.Join(c.workspace(), "pnpm-lock.yaml"), filepath.Join(c.dir, "ui", "pnpm-lock.yaml"),
		filepath.Join(c.dir, "pnpm-lock.yaml"),
	}
}

func (c *checker) locked() bool {
	return slices.ContainsFunc(c.lockfiles(), func(path string) bool {
		_, err := os.Stat(path)
		return err == nil
	})
}

// stale is whether the installed packages are missing, or older than the lockfile or package.json.
func (c *checker) stale() bool {
	var installed os.FileInfo
	for _, dir := range []string{filepath.Join(c.dir, "ui"), c.workspace(), c.dir} {
		if info, err := os.Stat(filepath.Join(dir, "node_modules", ".modules.yaml")); err == nil {
			installed = info
			break
		}
	}
	if installed == nil || !c.exists("ui/node_modules") {
		return true
	}
	for _, path := range append(c.lockfiles(), filepath.Join(c.dir, "ui", "package.json")) {
		if info, err := os.Stat(path); err == nil && info.ModTime().After(installed.ModTime()) {
			return true
		}
	}
	return false
}

// builtSince is whether the build that began at start wrote the facts of the UI. One that writes nothing leaves those
// of an earlier build, which say nothing of the source as it is.
func (c *checker) builtSince(start time.Time) bool {
	info, err := os.Stat(filepath.Join(c.dir, "ui", "dist", "ui-facts.json"))
	// With no facts at all the archive stage says so. A file system's clock may lag by a moment.
	return err != nil || !info.ModTime().Before(start.Add(-time.Second))
}

// scriptFailed reads the errors of the compiler, of the tests and of the build from what a script wrote. A script that
// failed always leaves at least one finding.
func (c *checker) scriptFailed(script string, r result) {
	output := escapes.ReplaceAllString(r.both(), "")
	n := c.typeErrors(output) + c.testErrors(output) + c.buildErrors(output)
	if n > 0 {
		return
	}
	rule := map[string]string{scriptTypecheck: RuleUIType, scriptTest: RuleUITest, scriptBuild: RuleUIBuild}[script]
	c.fail(StageUI, rule, "ui/package.json", 0, "pnpm run "+script+" failed; it ends:\n"+c.relative(r.tail()))
}

// typeErrors adds the errors of the TypeScript compiler.
func (c *checker) typeErrors(output string) int {
	ui := filepath.Join(c.dir, "ui")
	lines := strings.Split(output, "\n")
	n := 0
	for i, line := range lines {
		line = strings.TrimRight(line, "\r")
		at := tscPlain.FindStringSubmatch(line)
		if at == nil {
			at = tscPretty.FindStringSubmatch(line)
		}
		if at == nil {
			continue
		}
		// The last indented line under an error says the most: which property, and what was meant.
		message := at[4]
		for _, more := range lines[i+1:] {
			if !strings.HasPrefix(more, "  ") || strings.TrimSpace(more) == "" || more[2] == ' ' {
				break
			}
			message = strings.TrimSpace(more)
		}
		number, _ := strconv.Atoi(at[2])
		n++
		if c.full(StageUI) {
			break
		}
		c.fail(StageUI, RuleUIType, c.path(ui, at[1]), number, c.relative(at[3]+": "+message))
	}
	return n
}

// testErrors adds the failed tests of vitest.
func (c *checker) testErrors(output string) int {
	lines := strings.Split(output, "\n")
	n := 0
	var headed []string
	for i, line := range lines {
		if n > 0 && c.full(StageUI) {
			break
		}
		head := vitestFail.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if head == nil {
			continue
		}
		headed = append(headed, head[2])
		// Tests that failed alike stand under each other and share what follows.
		if i+1 < len(lines) && vitestFail.MatchString(lines[i+1]) {
			continue
		}
		message, file, number := c.failure(head[1], lines[i+1:])
		for _, name := range headed[:min(len(headed), maxPerStage)] {
			said := message
			if name != "" {
				said = name + ": " + message
			}
			c.fail(StageUI, RuleUITest, file, number, c.relative(said))
			n++
		}
		headed = nil
	}
	return n
}

// failure is the message of a failed test of testFile and its place, from the lines below its head.
func (c *checker) failure(testFile string, below []string) (string, string, int) {
	ui := filepath.Join(c.dir, "ui")
	message, file, number := "", c.path(ui, testFile), 0
	for _, line := range below {
		if vitestFail.MatchString(line) || strings.HasPrefix(line, "⎯") {
			break
		}
		if message == "" {
			message = strings.TrimSpace(line)
		}
		if place := vitestAt.FindStringSubmatch(line); place != nil && number == 0 {
			file = c.path(ui, place[1])
			number, _ = strconv.Atoi(place[2])
		}
	}
	return message, file, number
}

// buildErrors adds what the build said it failed on.
func (c *checker) buildErrors(output string) int {
	ui := filepath.Join(c.dir, "ui")
	lines := strings.Split(output, "\n")
	n := 0
	for i, line := range lines {
		if !strings.HasPrefix(strings.TrimSpace(line), "error during build:") {
			continue
		}
		for _, next := range lines[i+1:] {
			text := strings.TrimSpace(next)
			if text == "" {
				continue
			}
			rule, file, number, message := RuleUIBuild, "ui", 0, text
			if at := placed.FindStringSubmatch(text); at != nil {
				file = c.path(ui, at[1])
				number, _ = strconv.Atoi(at[2])
				message = at[3]
				if strings.HasPrefix(message, "TS") {
					rule = RuleUIType
				}
			}
			if !c.full(StageUI) {
				c.fail(StageUI, rule, file, number, c.relative(message))
			}
			n++
			break
		}
	}
	return n
}

// checkAdmission warns where a page is contributed and no test asks whether the host admits it.
func (c *checker) checkAdmission() {
	if !c.exists("ui/src/entry.ts") && !c.exists("ui/src/entry.tsx") {
		return
	}
	found := false
	// A folder that cannot be listed ends the walk, and the warning is then said.
	walked := fs.WalkDir(os.DirFS(filepath.Join(c.dir, "ui")), ".", func(path string, d fs.DirEntry, err error) error {
		switch {
		case err != nil:
			return err
		case d.IsDir() && (d.Name() == "node_modules" || d.Name() == "dist"):
			return fs.SkipDir
		case !d.Type().IsRegular() || !strings.HasSuffix(path, ".test.ts") && !strings.HasSuffix(path, ".test.tsx"):
			return nil
		}
		data, readErr := c.read("ui/"+path, maxText)
		if readErr == nil && admits.Match(data) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	if !found || walked != nil {
		c.report(StageUI, RuleNoAdmission, contract.SeverityWarning, "ui/src", 0,
			"No test asks whether the host admits the page.")
	}
}
