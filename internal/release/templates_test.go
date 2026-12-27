package release_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/release"
)

const (
	templateFile = "templates/ui/ui/package.json"
	nightly      = "0.0.0-nightly.20261226.180.1"
	newer        = "0.0.0-nightly.20261227.181.1"
	// check is how the release asks for the check of the template against an app build.
	check = "bash hack/templates-check.sh"
)

// goModFile is the go.mod of the template with a backend, and goModTemplate one that requires the SDK at version.
const goModFile = "templates/resource/go.mod.txt"

func goModTemplate(version string) string {
	return "module omniview.local/template-resource\n\ngo 1.27.0\n\n" +
		"require github.com/omniviewdev/plugin-sdk " + version + "\n"
}

// templateJSON is a package.json of the template that pins the three packages at version.
func templateJSON(version string) string {
	return `{
  "name": "template-ui",
  "dependencies": {
    "@omniviewdev/kit": "` + version + `",
    "@omniviewdev/runtime": "` + version + `",
    "react": "19.3.1"
  },
  "devDependencies": {
    "@omniviewdev/vite-plugin": "` + version + `"
  }
}
`
}

//nolint:gochecknoglobals // A fixed list.
var packages = []string{"@omniviewdev/kit", "@omniviewdev/runtime", "@omniviewdev/vite-plugin"}

// view is what npm view says of a package with these dist-tags and these versions, all published at since.
func view(latest, nightlyVersion string, since time.Time, versions ...string) string {
	published := map[string]time.Time{}
	for _, v := range versions {
		published[v] = since
	}
	answer, err := json.Marshal(map[string]any{
		"dist-tags": map[string]string{"latest": latest, "nightly": nightlyVersion},
		"versions":  versions,
		"time":      published,
	})
	if err != nil {
		panic(err)
	}
	return string(answer)
}

// published is npm with the same answer for all three packages: a nightly tag, and a day-old version of it and of the
// version that the fixture pins.
func published(nightlyVersion string) *commands {
	const latest = "0.36.0"
	c := &commands{views: map[string]string{}}
	for _, name := range packages {
		c.views[name] = view(latest, nightlyVersion, time.Now().Add(-24*time.Hour), latest, nightly, nightlyVersion)
	}
	return c
}

func (f *fixture) template() string {
	f.t.Helper()
	data, err := os.ReadFile(filepath.Join(f.dir, templateFile))
	require.NoError(f.t, err)
	return string(data)
}

func (f *fixture) passing(c *commands) release.ProtoTools {
	tools := c.tools()
	tools.ContractCheck = (&recorder{}).tools().ContractCheck
	return tools
}

func (f *fixture) clean() {
	f.t.Helper()
	require.Empty(f.t, git(f.t, f.dir, "status", "--porcelain"))
}

func checks(c *commands) []string {
	var ran []string
	for _, line := range c.ran {
		if strings.HasPrefix(line, check) {
			ran = append(ran, line)
		}
	}
	return ran
}

// A newer publish is no reason to hold a tag back: it is said, and --write takes it.
func TestAPinThatIsBehindIsSaidAndWriteMovesIt(t *testing.T) {
	f := newFixture(t)
	c := published(newer)

	plan, err := f.run(release.Options{Version: "0.2.0", NoFetch: true}, f.passing(c))
	require.NoError(t, err)
	require.Equal(t, nightly, plan.Pinned)
	require.Equal(t, "the newest of the nightly line is "+newer+" (--write moves the template to it)", plan.PinNote)
	require.Equal(t, newer, plan.CheckedAgainst, "the app build of the newest runtime")
	require.Equal(t, []string{check + " --app " + newer}, checks(c), "the template as it is")
	require.Empty(t, plan.MovedPins)
	f.clean()

	c.ran = nil
	plan, err = f.run(release.Options{Version: "0.2.0", Write: true, NoFetch: true}, f.passing(c))
	require.NoError(t, err)
	require.Equal(t, []string{check + " --app " + newer + " --pins " + newer}, checks(c), "what it is about to write")
	require.Equal(t, templateJSON(newer), f.template())
	require.Len(t, plan.MovedPins, 3)
	require.Empty(t, plan.PinNote)

	// Merged, a second --write changes nothing.
	git(t, f.dir, "add", "-A")
	git(t, f.dir, "commit", "-q", "-m", "release v0.2.0")
	f.push()
	plan, err = f.run(release.Options{Version: "0.2.0", Write: true, NoFetch: true}, f.passing(c))
	require.NoError(t, err)
	require.Empty(t, plan.MovedPins)
	f.clean()
}

func TestANightlyTagThatWentBackIsSaid(t *testing.T) {
	f := newFixture(t)
	older := "0.0.0-nightly.20261225.179.1"
	plan, err := f.run(release.Options{Version: "0.2.0", NoFetch: true}, f.passing(published(older)))
	require.NoError(t, err)
	require.Equal(t, "the nightly tag of npm names the older "+older+" (--write goes back to it)", plan.PinNote)
}

// kept is a --write that leaves the pin, writes the section and says why.
func (f *fixture) kept(c *commands, why string) {
	f.t.Helper()
	plan, err := f.run(release.Options{Version: "0.2.0", Write: true, NoFetch: true}, f.passing(c))
	require.NoError(f.t, err)
	require.Equal(f.t, nightly, plan.Pinned)
	require.Empty(f.t, plan.MovedPins)
	require.Contains(f.t, plan.PinNote, "--write keeps the pin: ")
	require.Contains(f.t, plan.PinNote, why)
	require.NotContains(f.t, plan.PinNote, "\n")
	require.Equal(f.t, templateJSON(nightly), f.template())
	require.FileExists(f.t, filepath.Join(f.dir, "CHANGELOG.md"), "the release goes on")
}

func TestThreePackagesThatDifferOnTheLine(t *testing.T) {
	f := newFixture(t)
	c := published(newer)
	c.views["@omniviewdev/kit"] = view("0.36.0", nightly, time.Now(), nightly)

	plan, err := f.run(release.Options{Version: "0.2.0", NoFetch: true}, f.passing(c))
	require.NoError(t, err, "the pin is as good as before")
	require.Contains(t, plan.PinNote, "differ under nightly")
	f.kept(c, "differ under nightly")
}

// A broken nightly, or one that npm does not hold whole, does not stop a release whose own pin is good.
func TestANewestThatCannotBeUsedDoesNotStopWrite(t *testing.T) {
	broken := published(newer)
	broken.fail = map[string]error{check + " --app " + newer + " --pins " + newer: errors.New("exit status 1")}
	half := published(newer)
	half.views["@omniviewdev/kit"] = view("0.36.0", newer, time.Now(), nightly)
	for name, tc := range map[string]struct {
		npm *commands
		why string
	}{
		"it does not fit":        {broken, "does not install, build or fit"},
		"npm does not hold it":   {half, "@omniviewdev/kit@" + newer + ", which the template would pin, is not on npm"},
		"the line names nothing": {published(""), "names no version"},
		"it is not a version":    {published(`1.0.0", "x": "`), "names no version"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			if tc.why == "names no version" {
				// The app build that the pin is checked against is that of the nightly, which the runtime still names.
				tc.npm.views["@omniviewdev/runtime"] = view("0.36.0", nightly, time.Now(), nightly)
			}
			f.kept(tc.npm, tc.why)
		})
	}
}

// A --write that can neither move the pin nor keep it says both reasons: the advice to run --write alone would be to do
// what was just done.
func TestWriteSaysWhyItCouldNotMoveEither(t *testing.T) {
	f := newFixture(t)
	c := published(newer)
	for _, name := range []string{"@omniviewdev/kit", "@omniviewdev/runtime", "@omniviewdev/vite-plugin"} {
		c.views[name] = view("0.36.0", newer, time.Now().Add(-40*24*time.Hour), nightly)
	}
	c.fail = map[string]error{check + " --app " + newer + " --pins " + newer: errors.New("exit status 1")}
	_, err := f.run(release.Options{Version: "0.2.0", Write: true, NoFetch: true}, f.passing(c))
	require.ErrorContains(t, err, "more than 30 days old")
	require.ErrorContains(t, err, "and the newest of the line cannot be used either:")
}

func TestAPinThatIsGoneOrOldIsRefused(t *testing.T) {
	now := time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)
	gone := published(newer)
	gone.views["@omniviewdev/vite-plugin"] = view("0.36.0", newer, time.Now(), newer)
	old := func(age time.Duration) *commands {
		c := &commands{views: map[string]string{}}
		for _, name := range packages {
			c.views[name] = view("0.36.0", nightly, now.Add(-age), nightly)
		}
		return c
	}
	day := 24 * time.Hour
	for name, tc := range map[string]struct {
		npm  *commands
		now  time.Time
		says string
	}{
		"a version that npm does not hold": {gone, time.Time{}, "@omniviewdev/vite-plugin@" + nightly},
		"a version of 31 days":             {old(31 * day), now, "is more than 30 days old"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			_, err := f.run(release.Options{Version: "0.2.0", NoFetch: true, Now: tc.now}, f.passing(tc.npm))
			require.Equal(t, release.ReasonPins, refusal(t, err))
			require.Contains(t, err.Error(), tc.says)
			require.Empty(t, checks(tc.npm), "nothing is built from such a pin")
			f.clean()
		})
	}
	t.Run("a version of 30 days", func(t *testing.T) {
		f := newFixture(t)
		_, err := f.run(release.Options{Version: "0.2.0", NoFetch: true, Now: now}, f.passing(old(30*day)))
		require.NoError(t, err)
	})
	t.Run("an old pin that --write replaces", func(t *testing.T) {
		f := newFixture(t)
		c := &commands{views: map[string]string{}}
		for _, name := range packages {
			c.views[name] = `{"dist-tags":{"latest":"0.36.0","nightly":"` + newer + `"},"versions":["` + nightly + `","` +
				newer + `"],"time":{"` + nightly + `":"2026-12-01T00:00:00Z","` + newer + `":"2027-02-28T00:00:00Z"}}`
		}
		_, err := f.run(release.Options{Version: "0.2.0", NoFetch: true, Now: now}, f.passing(c))
		require.Equal(t, release.ReasonPins, refusal(t, err))
		_, err = f.run(release.Options{Version: "0.2.0", Write: true, NoFetch: true, Now: now}, f.passing(c))
		require.NoError(t, err)
		require.Equal(t, templateJSON(newer), f.template())
	})
}

func TestATemplateThatNoAppBuildFitsIsRefused(t *testing.T) {
	f := newFixture(t)
	c := published(newer)
	c.fail = map[string]error{check: errors.New("exit status 1")}
	for _, write := range []bool{false, true} {
		_, err := f.run(release.Options{Version: "0.2.0", Write: write, NoFetch: true}, f.passing(c))
		require.Equal(t, release.ReasonPins, refusal(t, err))
		require.Contains(t, err.Error(), "does not install, build or fit the app build of @omniviewdev/runtime@"+newer)
		f.clean()
	}
}

// An index names the commit that is tagged, which is not the one that --write moves the pins of.
func TestPinsThatMoveRefuseAnIndex(t *testing.T) {
	f := newFixture(t)
	index := filepath.Join(t.TempDir(), "index.json")
	_, err := f.run(release.Options{Version: "0.2.0", Write: true, IndexOut: index, NoFetch: true},
		f.passing(published(newer)))
	require.Equal(t, release.ReasonPins, refusal(t, err))
	require.NoFileExists(t, index)
	f.clean()

	_, err = f.run(release.Options{Version: "0.2.0", IndexOut: index, NoFetch: true},
		f.passing(published(newer)))
	require.NoError(t, err, "behind, and nothing moves")
	require.FileExists(t, index)
}

func TestTheLineOfThePins(t *testing.T) {
	for name, tc := range map[string]struct {
		latest map[string]string
		want   string
	}{
		"latest is older than the template needs": {map[string]string{}, newer},
		"latest is a bootstrap":                   {map[string]string{"@omniviewdev/kit": "0.0.0-bootstrap.1"}, newer},
		"two of three have the release": {map[string]string{
			"@omniviewdev/runtime": "0.37.0", "@omniviewdev/vite-plugin": "0.37.0",
		}, newer},
		"latest is a release candidate": {map[string]string{
			"@omniviewdev/kit": "0.37.0-rc.1", "@omniviewdev/runtime": "0.37.0-rc.1",
			"@omniviewdev/vite-plugin": "0.37.0-rc.1",
		}, newer},
		"all three have the release": {map[string]string{
			"@omniviewdev/kit": "0.37.1", "@omniviewdev/runtime": "0.37.1", "@omniviewdev/vite-plugin": "0.37.1",
		}, "0.37.1"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			c := &commands{views: map[string]string{}}
			for _, pkg := range packages {
				latest := tc.latest[pkg]
				if latest == "" {
					latest = "0.36.0"
				}
				c.views[pkg] = view(latest, newer, time.Now(), latest, nightly, newer)
			}
			plan, err := f.run(release.Options{Version: "0.2.0", Write: true, NoFetch: true}, f.passing(c))
			require.NoError(t, err)
			require.Equal(t, tc.want, plan.Pinned)
			require.Equal(t, templateJSON(tc.want), f.template())
		})
	}
}

func TestWhatNpmDoesNotSayIsRefused(t *testing.T) {
	answering := func(answer string) *commands {
		c := &commands{views: map[string]string{}}
		for _, name := range packages {
			c.views[name] = answer
		}
		return c
	}
	down := &commands{fail: map[string]error{"npm view": errors.New("exit status 1")}}
	for name, tc := range map[string]struct {
		npm  *commands
		says string
	}{
		"npm does not answer":        {down, "is not known"},
		"npm is not installed":       {&commands{missing: map[string]bool{"npm": true}}, "npm is not installed"},
		"no JSON":                    {answering("E404"), "gave no answer"},
		"no dist-tags":               {answering(`{"versions":["` + nightly + `"]}`), "gave no answer"},
		"an answer of another shape": {answering(`{"dist-tags":[]}`), "gave no answer"},
		"no time of the version": {answering(`{"dist-tags":{"nightly":"` + nightly + `"},"versions":["` + nightly +
			`"],"time":{}}`), "does not say when"},
		"no app build to check against": {published(""), "npm names no nightly"},
		"an answer without end":         {answering(strings.Repeat("1", 17<<20)), "is not known"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			_, err := f.run(release.Options{Version: "0.2.0", Write: true, NoFetch: true}, f.passing(tc.npm))
			require.Equal(t, release.ReasonPins, refusal(t, err))
			require.Contains(t, err.Error(), tc.says)
			f.clean()
		})
	}
}

// Warnings of npm stand before its answer.
func TestAWarningBesideTheAnswerIsPassedOver(t *testing.T) {
	f := newFixture(t)
	c := published(nightly)
	for _, pkg := range packages {
		c.views[pkg] = "npm warn config optional Use --omit=optional\n" + c.views[pkg] + "\n"
	}
	_, err := f.run(release.Options{Version: "0.2.0", NoFetch: true}, f.passing(c))
	require.NoError(t, err)
}

func TestATemplateThatDoesNotPinTheThreeIsRefused(t *testing.T) {
	for name, tc := range map[string]struct{ text, says string }{
		"a pin is missing": {`{"dependencies":{"@omniviewdev/kit":"` + nightly + `"}}`,
			"does not pin @omniviewdev/runtime exactly once"},
		"two versions": {strings.Replace(templateJSON(nightly), nightly, newer, 1), "at one exact version"},
		"a range":      {strings.ReplaceAll(templateJSON(nightly), nightly, "^0.36.0"), "at one exact version"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			write(t, f.dir, templateFile, tc.text)
			git(t, f.dir, "commit", "-qam", "broken template")
			f.push()
			_, err := f.run(release.Options{Version: "0.2.0", Write: true, NoFetch: true}, (&recorder{}).tools())
			require.Equal(t, release.ReasonPins, refusal(t, err))
			require.Contains(t, err.Error(), tc.says)
		})
	}
}

// A program that leaves a child behind, which holds its output, does not hold the release past its deadline.
func TestAChildThatHoldsTheOutputIsNotWaitedFor(t *testing.T) {
	if _, err := os.Stat("/bin/sh"); err != nil {
		t.Skip("no /bin/sh")
	}
	started := time.Now()
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	var out strings.Builder
	err := release.DefaultProtoTools().Run(ctx, t.TempDir(), &out, "/bin/sh", "-c", "sleep 60 & wait")
	require.Error(t, err)
	require.Less(t, time.Since(started), 30*time.Second)
}

// The plugin that the ov of a release writes is built with that release, so the template is to require it.
func TestTheGoTemplateRequiresTheRelease(t *testing.T) {
	f := newFixture(t)
	f.ownGoMod = true
	write(t, f.dir, goModFile, goModTemplate("v0.2.0"))
	c := published(nightly)

	_, err := f.run(release.Options{Version: "0.3.0", NoFetch: true}, f.passing(c))
	require.ErrorContains(t, err, "requires plugin-sdk v0.2.0 and the release is v0.3.0: run with --write")

	plan, err := f.run(release.Options{Version: "0.3.0", Write: true, NoFetch: true}, f.passing(c))
	require.NoError(t, err)
	require.Equal(t, "v0.2.0", plan.MovedSDK)
	data, err := os.ReadFile(filepath.Join(f.dir, goModFile))
	require.NoError(t, err)
	require.Equal(t, goModTemplate("v0.3.0"), string(data))
}
