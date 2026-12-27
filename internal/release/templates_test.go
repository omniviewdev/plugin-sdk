package release_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/release"
)

const (
	templateFile = "templates/ui/ui/package.json"
	nightly      = "0.0.0-nightly.20261226.180.1"
	newer        = "0.0.0-nightly.20261227.181.1"
)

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

// published is npm with the same dist-tags for all three packages.
func published(latest, nightlyVersion string) *commands {
	answer := `{"latest":"` + latest + `","nightly":"` + nightlyVersion + `"}`
	c := &commands{tags: map[string]string{}}
	for _, name := range packages {
		c.tags[name] = answer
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

func TestStalePinsAreRefusedAndWriteMovesThem(t *testing.T) {
	f := newFixture(t)
	tools := f.passing(published("0.36.0", newer))

	_, err := f.run(release.Options{Version: "0.2.0", NoFetch: true}, tools)
	require.Equal(t, release.ReasonPins, refusal(t, err))
	require.Contains(t, err.Error(), "@omniviewdev/kit@"+nightly)
	require.Contains(t, err.Error(), "the newest of the nightly line is "+newer)
	require.Empty(t, git(t, f.dir, "status", "--porcelain"))

	plan, err := f.run(release.Options{Version: "0.2.0", Write: true, NoFetch: true}, tools)
	require.NoError(t, err)
	require.Equal(t, templateJSON(newer), f.template())
	require.Len(t, plan.MovedPins, 3)
	require.FileExists(t, filepath.Join(f.dir, "CHANGELOG.md"))

	// Merged, the release is clear; a second --write changes nothing.
	git(t, f.dir, "add", "-A")
	git(t, f.dir, "commit", "-q", "-m", "release v0.2.0")
	f.push()
	for _, write := range []bool{false, true} {
		plan, err = f.run(release.Options{Version: "0.2.0", Write: write, NoFetch: true}, tools)
		require.NoError(t, err)
		require.Empty(t, plan.MovedPins)
		require.Equal(t, newer, plan.Pinned)
		require.Empty(t, git(t, f.dir, "status", "--porcelain"))
	}
}

// An index names the commit that is tagged, which is not the one that --write moves the pins of.
func TestStalePinsRefuseAnIndex(t *testing.T) {
	f := newFixture(t)
	index := filepath.Join(t.TempDir(), "index.json")
	_, err := f.run(release.Options{Version: "0.2.0", Write: true, IndexOut: index, NoFetch: true},
		f.passing(published("0.36.0", newer)))
	require.Equal(t, release.ReasonPins, refusal(t, err))
	require.NoFileExists(t, index)
	require.Empty(t, git(t, f.dir, "status", "--porcelain"))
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
			c := &commands{tags: map[string]string{}}
			for _, pkg := range packages {
				latest := tc.latest[pkg]
				if latest == "" {
					latest = "0.36.0"
				}
				c.tags[pkg] = `{"latest":"` + latest + `","nightly":"` + newer + `"}`
			}
			plan, err := f.run(release.Options{Version: "0.2.0", Write: true, NoFetch: true}, f.passing(c))
			require.NoError(t, err)
			require.Equal(t, tc.want, plan.Pinned)
			require.Equal(t, templateJSON(tc.want), f.template())
		})
	}
}

func TestPinsThatCannotBeKnownAreRefused(t *testing.T) {
	differing := published("0.36.0", newer)
	differing.tags["@omniviewdev/kit"] = `{"latest":"0.36.0","nightly":"` + nightly + `"}`
	down := &commands{fail: map[string]error{"npm view": errors.New("exit status 1")}}
	absent := &commands{missing: map[string]bool{"npm": true}}
	for name, tc := range map[string]struct {
		npm  *commands
		says string
	}{
		"the three differ":       {differing, "differ under nightly"},
		"npm does not answer":    {down, "is not known"},
		"npm is not installed":   {absent, "npm is not installed"},
		"no JSON":                {published(`"`, newer), "gave no dist-tags"},
		"no version on the line": {published("0.36.0", ""), "names none under nightly"},
		"not a version":          {published("0.36.0", `1.0.0\", \"x\": \"`), "names none under nightly"},
		"an answer without end":  {published("0.36.0", strings.Repeat("1", 1<<20)), "is not known"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			_, err := f.run(release.Options{Version: "0.2.0", Write: true, NoFetch: true}, f.passing(tc.npm))
			require.Equal(t, release.ReasonPins, refusal(t, err))
			require.Contains(t, err.Error(), tc.says)
			require.Empty(t, git(t, f.dir, "status", "--porcelain"))
		})
	}
}

// Warnings of npm stand before its answer.
func TestAWarningBesideTheAnswerIsPassedOver(t *testing.T) {
	f := newFixture(t)
	c := published("0.36.0", nightly)
	for _, pkg := range packages {
		c.tags[pkg] = "npm warn config optional Use --omit=optional\n" + c.tags[pkg] + "\n"
	}
	_, err := f.run(release.Options{Version: "0.2.0", NoFetch: true}, f.passing(c))
	require.NoError(t, err)
}

func TestATemplateThatDoesNotPinTheThreeIsRefused(t *testing.T) {
	f := newFixture(t)
	write(t, f.dir, templateFile, `{"dependencies":{"@omniviewdev/kit":"`+nightly+`"}}`)
	git(t, f.dir, "commit", "-qam", "broken template")
	f.push()
	_, err := f.run(release.Options{Version: "0.2.0", Write: true, NoFetch: true}, (&recorder{}).tools())
	require.Equal(t, release.ReasonPins, refusal(t, err))
	require.Contains(t, err.Error(), "does not pin @omniviewdev/runtime exactly once")
}
