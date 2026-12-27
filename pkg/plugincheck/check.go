package plugincheck

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// Options is one check.
type Options struct {
	// Dir is the folder of the plugin, which holds plugin.yaml.
	Dir string
	// Quick starts no program: the manifest, the versions, the data files and the publishing data.
	Quick bool
	// Publish makes an error of what would keep the plugin from being published well.
	Publish bool
	// SourceMaps packs the source maps of the built UI, which publishes the source they hold. Without it a build
	// that wrote one is an error, as ov plugin pack refuses it.
	SourceMaps bool
	// Owners are plugins that this one requires connections of, each a folder that holds plugin.yaml or the file
	// itself. A pair that the manifest asks and an owner does not export is a warning.
	Owners []string
	// Apps are builds of Omniview to compare with: a version of @omniviewdev/runtime, or a tag such as nightly. With
	// none, the app of the installed runtime is compared with, and nothing is fetched.
	Apps []string
	// CacheDir is where the contracts of app builds are kept; empty is the user's cache folder.
	CacheDir string
	// Output, when set, receives what the programs write.
	Output io.Writer
	// Timeout is how long one program has; zero is ten minutes.
	Timeout time.Duration
}

func (o Options) timeout() time.Duration {
	if o.Timeout > 0 {
		return o.Timeout
	}
	return defaultTimeout
}

// checker is the state of one run.
type checker struct {
	opts Options
	dir  string
	// temp is where the run writes what it builds; nothing else is written by the check itself.
	temp string
	// goTemp is where go builds; it goes with the check also when go is killed.
	goTemp string
	// output guards Options.Output, which programs that run at once write to.
	output sync.Mutex

	// meta is the manifest, and manifest its bytes; meta is nil when it does not load.
	meta     *config.PluginMeta
	manifest []byte

	mu       sync.Mutex
	findings []contract.Finding
	held     map[string]int
	// flooded is a stage that held as much as it takes, so that not all findings were counted.
	flooded bool

	// What the build stages made: the folder of binaries, whether the UI was built, and the facts of the archive.
	binaries string
	uiBuilt  bool
	facts    []byte

	targets []Target
	sizes   []Size

	// sources are the sources of the UI once they were read.
	sources map[string]string
	// exported are the types that the owners of the options export.
	exported []exporter
	// notLooked names what the rules of what says nothing could not look at.
	notLooked []string

	// bundled is closed when the UI is built, or will not be: tests of either language may read what it wrote.
	bundled     chan struct{}
	onceBundled sync.Once
}

func (c *checker) doneBundling() { c.onceBundled.Do(func() { close(c.bundled) }) }

func (c *checker) add(findings ...contract.Finding) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.findings = append(c.findings, findings...)
	if c.held == nil {
		c.held = map[string]int{}
	}
	for _, f := range findings {
		c.held[f.Stage]++
	}
}

// maxPerStage bounds what a flood of errors can make a check hold and work on.
const maxPerStage = 1000

// full is whether the stage holds as many findings as it is to take.
func (c *checker) full(stage string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.flooded = c.flooded || c.held[stage] >= maxPerStage
	return c.held[stage] >= maxPerStage
}

func (c *checker) report(stage, rule string, severity contract.Severity, file string, line int, message string) {
	c.add(finding(stage, rule, severity, file, line, message))
}

func (c *checker) fail(stage, rule, file string, line int, message string) {
	c.report(stage, rule, contract.SeverityError, file, line, message)
}

// errorsOf is how many errors the stage has found.
func (c *checker) errorsOf(stage string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, f := range c.findings {
		if f.Stage == stage && f.Severity == contract.SeverityError {
			n++
		}
	}
	return n
}

func (c *checker) anyError() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.ContainsFunc(c.findings, func(f contract.Finding) bool { return f.Severity == contract.SeverityError })
}

// outcome is what a stage says of itself: it ran, or why it did not. blocked is for a stage that was asked for and
// could not run.
type outcome struct {
	skipped         string
	blocked, absent bool
}

//nolint:gochecknoglobals // A value.
var ran = outcome{}

func notRun(why string) outcome   { return outcome{skipped: why} }
func couldNot(why string) outcome { return outcome{skipped: why, blocked: true} }
func nothing(why string) outcome  { return outcome{skipped: why, absent: true} }

// timed runs a stage and turns what it says into its line of the report.
func (c *checker) timed(name string, run func() outcome) Stage {
	start := time.Now()
	said := run()
	stage := Stage{Stage: name, State: StatePassed, Seconds: time.Since(start).Round(time.Millisecond).Seconds()}
	switch {
	case c.errorsOf(name) > 0:
		stage.State, stage.Reason, stage.blocked = StateFailed, said.skipped, said.blocked
	case said.skipped != "":
		stage.State, stage.Reason, stage.blocked, stage.absent = StateNotRun, oneLine(said.skipped), said.blocked, said.absent
	}
	return stage
}

// Run checks the folder of opts. Every stage that can run does, whatever an earlier one found. An error is a failure of
// the check itself; what is wrong with the plugin is in the report.
func Run(ctx context.Context, opts Options) (Report, error) {
	for _, app := range opts.Apps {
		if err := CheckAppSpec(app); err != nil {
			return Report{}, err
		}
	}
	if opts.Quick && len(opts.Apps) > 0 {
		return Report{}, errors.New("plugincheck: an app is compared with what is built: a quick check builds nothing")
	}
	dir, err := filepath.Abs(opts.Dir)
	if err != nil {
		return Report{}, err
	}
	temp, err := os.MkdirTemp("", "ov-check-*")
	if err != nil {
		return Report{}, err
	}
	defer func() { _ = os.RemoveAll(temp) }()
	c := &checker{opts: opts, dir: dir, temp: temp, goTemp: temp, bundled: make(chan struct{})}
	// An author who set GOTMPDIR may not be able to run programs in the usual temporary folder.
	if own := os.Getenv("GOTMPDIR"); own != "" {
		// The author's own environment names the folder, as it does for the go command.
		goTemp, mkErr := os.MkdirTemp(own, "ov-check-*")
		if mkErr != nil {
			return Report{}, mkErr
		}
		defer func() { _ = os.RemoveAll(goTemp) }() //nolint:gosec // The folder made above.
		c.goTemp = goTemp
	}

	stages := []Stage{c.timed(StageManifest, c.checkManifest)}
	if opts.Quick {
		stages = append(stages, c.timed(StageVersions, c.checkVersions))
		c.checkWritten(ctx)
	} else {
		var build sync.WaitGroup
		var goStage, uiStage Stage
		build.Go(func() { goStage = c.timed(StageGo, func() outcome { return c.checkGo(ctx) }) })
		build.Go(func() {
			defer c.doneBundling()
			uiStage = c.timed(StageUI, func() outcome { return c.checkUI(ctx) })
		})
		build.Wait()
		// After both builds: the offers are the UI's, and the actions they name the backend's.
		c.checkWritten(ctx)
		uiStage = c.restated(uiStage)
		// After the builds, which download the SDK that the versions are compared with.
		stages = append(stages, c.timed(StageVersions, c.checkVersions), goStage, uiStage,
			c.timed(StageArchive, func() outcome { return c.checkArchive(ctx) }),
			c.timed(StageContract, func() outcome { return c.checkContract(ctx) }))
	}
	stages = append(stages, c.timed(StagePublish, c.checkPublish))
	if err = ctx.Err(); err != nil {
		return Report{}, errors.Join(errors.New("plugincheck: the check was interrupted"), err)
	}

	for i := range stages {
		stages[i] = c.restated(stages[i])
	}
	report := Report{
		Format: Format, Stages: stages, Targets: c.targets, Sizes: c.sizes, Findings: order(c.findings, c.flooded),
		Asks: Asks{Capabilities: []string{}, Connections: []Connection{}},
	}
	report.NotCompared = c.notLooked
	if report.Targets == nil {
		report.Targets = []Target{}
	}
	if report.Sizes == nil {
		report.Sizes = []Size{}
	}
	if c.meta != nil {
		report.Subject = contract.Plugin{ID: oneLine(c.meta.ID), Version: oneLine(c.meta.Version)}
		report.Asks = asks(*c.meta)
	}
	report.Verdict = verdict(report, opts.Quick)
	return report, nil
}

// restated is the stage with what was found after it ran.
func (c *checker) restated(stage Stage) Stage {
	if c.errorsOf(stage.Stage) > 0 {
		stage.State = StateFailed
	}
	return stage
}

// verdict is fail for an error, pass only when an app build was compared with all that the plugin uses, and unverified
// otherwise.
func verdict(report Report, quick bool) contract.VerifyVerdict {
	if report.Errors() > 0 {
		return contract.VerifyFail
	}
	compared := func(t Target) bool { return t.Fit == contract.FitFits && len(t.NotCompared) == 0 }
	if quick || report.Incomplete() || len(report.NotCompared) > 0 || len(report.Targets) == 0 ||
		slices.ContainsFunc(report.Targets, func(t Target) bool { return !compared(t) }) {
		return contract.VerifyUnverified
	}
	return contract.VerifyPass
}

func asks(meta config.PluginMeta) Asks {
	out := Asks{Capabilities: []string{}, Connections: []Connection{}}
	for _, capability := range meta.Capabilities {
		out.Capabilities = append(out.Capabilities, oneLine(capability))
	}
	if meta.Requires == nil {
		return out
	}
	// An entry for each grant: the operations of one are never said of the types of another.
	for _, r := range meta.Requires.Connections {
		for _, grant := range r.AsGrants() {
			operations := []string{}
			for _, operation := range grant.Operations {
				operations = append(operations, oneLine(operation))
			}
			out.Connections = append(out.Connections, Connection{
				Plugin: oneLine(r.Plugin), Operations: operations, ResourceTypes: len(grant.ResourceTypes),
				Optional: r.Optional,
			})
		}
	}
	return out
}
