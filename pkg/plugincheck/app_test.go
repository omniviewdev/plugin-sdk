//go:build unix

package plugincheck_test

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/plugincheck"
)

// member is one entry of a package's tarball.
type member struct {
	name, body, link string
	kind             byte
	// size is what the header claims, when it is not the length of body.
	size int64
}

// build is an @omniviewdev/runtime package as npm pack gives it: of the version, comparing itself as comparesAs, with
// the index of this SDK.
func build(t *testing.T, version, comparesAs string) []member {
	t.Helper()
	sdk, err := os.ReadFile(filepath.Join("..", "contract", "index.json"))
	require.NoError(t, err)
	return []member{
		{name: "package/package.json", body: `{"name":"@omniviewdev/runtime","version":"` + version + `"}`},
		{name: "package/dist/index.js", body: "export {}\n"},
		{name: "package/dist/contract/index.json", body: `{"format":"omniview.contract-index/v1",` +
			`"build":{"owner":"host","version":"` + version + `"},"surfaces":[]}`},
		{name: "package/dist/contract/app.json", body: `{"version":"` + version + `","comparesAs":"` + comparesAs +
			`","sdk":"v0.99.0"}`},
		{name: "package/dist/contract/sdk/pkg/contract/index.json", body: string(sdk)},
	}
}

// capabilities is the surface of the capabilities that a manifest names.
const capabilities = "sdk/capabilities@1"

func without(members []member, prefix string) []member {
	return slices.DeleteFunc(slices.Clone(members), func(m member) bool { return strings.HasPrefix(m.name, prefix) })
}

func changed(members []member, name, body string) []member {
	out := slices.Clone(members)
	for i := range out {
		if out[i].name == name {
			out[i].body = body
			return out
		}
	}
	return append(out, member{name: name, body: body})
}

func tarball(t *testing.T, members []member) []byte {
	t.Helper()
	var out bytes.Buffer
	zipped := gzip.NewWriter(&out)
	entries := tar.NewWriter(zipped)
	for _, m := range members {
		header := &tar.Header{Name: m.name, Mode: 0o644, Typeflag: tar.TypeReg, Size: int64(len(m.body)), Linkname: m.link}
		if m.kind != 0 {
			header.Typeflag, header.Size = m.kind, 0
		}
		if m.size != 0 {
			header.Size = m.size
		}
		require.NoError(t, entries.WriteHeader(header))
		if m.size != 0 {
			// The body of a huge entry is zeros, which gzip makes small.
			zeros := make([]byte, 1<<20)
			for left := m.size; left > 0; left -= int64(len(zeros)) {
				_, err := entries.Write(zeros[:min(left, int64(len(zeros)))])
				require.NoError(t, err)
			}
			continue
		}
		if header.Size > 0 {
			_, err := entries.Write([]byte(m.body))
			require.NoError(t, err)
		}
	}
	require.NoError(t, entries.Close())
	require.NoError(t, zipped.Close())
	return out.Bytes()
}

// lacking is the SDK index of the build without one item of one of its surfaces.
func lacking(t *testing.T, data, surface, item string) string {
	t.Helper()
	index, err := contract.ParseIndex([]byte(data))
	require.NoError(t, err)
	found := false
	for i := range index.Surfaces {
		if row := &index.Surfaces[i]; row.ID == surface {
			row.Items = slices.DeleteFunc(row.Items, func(it contract.Item) bool { return it.Key == item })
			row.Digest, found = contract.ItemsDigest(row.Items), true
		}
	}
	require.True(t, found, surface)
	out, err := contract.MarshalIndex(index)
	require.NoError(t, err)
	return string(out)
}

// registry is a stand-in for npm. It gives the package file named after what is asked of it, and says what ran.
type registry struct{ dir, log, cache string }

func npm(t *testing.T) registry {
	t.Helper()
	r := registry{dir: t.TempDir(), cache: t.TempDir()}
	r.log = filepath.Join(r.dir, "ran")
	fake(t, "npm", `echo "$*" >> `+r.log+`
[ -f package.json ] || { echo 'npm would look for a project above' >&2; exit 1; }
spec=${2#@omniviewdev/runtime@}
held=`+r.dir+`/$spec.tgz
if [ -f $held ]; then cp $held ./omniviewdev-runtime-$spec.tgz
else printf 'npm error code E404\nnpm error 404 Not Found - GET https://user:s3cret@registry.invalid/x\n' >&2; exit 1
fi`)
	return r
}

func (r registry) publish(t *testing.T, spec string, data []byte) {
	t.Helper()
	require.NoError(t, os.WriteFile(filepath.Join(r.dir, spec+".tgz"), data, 0o600))
}

func (r registry) runs(t *testing.T) []string {
	t.Helper()
	data, err := os.ReadFile(r.log)
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

// files lists what the cache holds.
func (r registry) held(t *testing.T) []string {
	t.Helper()
	var found []string
	require.NoError(t, filepath.WalkDir(r.cache, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, relErr := filepath.Rel(r.cache, path)
			require.NoError(t, relErr)
			found = append(found, filepath.ToSlash(rel))
		}
		return err
	}))
	return found
}

func against(t *testing.T, r registry, dir string, apps ...string) plugincheck.Report {
	t.Helper()
	return check(t, plugincheck.Options{Dir: dir, Apps: apps, CacheDir: r.cache})
}

func asking(minimum string) map[string]string {
	plugin := files()
	plugin["plugin.yaml"] += "min_ide_version: " + minimum + "\n"
	return plugin
}

func TestAnAppThatIsOlderThanThePluginAsksForRefusesIt(t *testing.T) {
	r := npm(t)
	r.publish(t, "nightly", tarball(t, build(t, "0.0.0-nightly.1", "0.35.2")))
	report := against(t, r, write(t, asking("0.37.0")), "nightly")
	require.Equal(t, []string{"error app.too-old"}, rules(report), report.Findings)
	require.Equal(t, contract.VerifyFail, report.Verdict)
	require.Equal(t, "plugin.yaml", report.Findings[0].File)
	require.Contains(t, report.Findings[0].Message, "0.35.2")
	require.Contains(t, report.Findings[0].Message, "0.37.0")
	require.NotEmpty(t, report.Findings[0].Hint)
	require.Equal(t, "@omniviewdev/runtime@0.0.0-nightly.1", report.Targets[0].App)
	require.Equal(t, contract.FitTooNew, report.Targets[0].Fit)
}

func TestAnAppThatHasAllThatThePluginUsesIsAPass(t *testing.T) {
	r := npm(t)
	r.publish(t, "0.37.0", tarball(t, build(t, "0.37.0", "0.37.0")))
	report := against(t, r, write(t, asking("0.37.0")), "0.37.0")
	require.Empty(t, rules(report), report.Findings)
	require.Equal(t, contract.VerifyPass, report.Verdict, report.Targets)
	require.Equal(t, contract.FitFits, report.Targets[0].Fit)
	require.Empty(t, report.Targets[0].NotCompared)
	require.Equal(t, "npm", report.Targets[0].From)
}

func TestWhatTheAppLacksIsNamed(t *testing.T) {
	r := npm(t)
	members := build(t, "0.37.0", "0.37.0")
	old := lacking(t, members[4].body, capabilities, "capability:agent")
	r.publish(t, "0.37.0", tarball(t, changed(members, members[4].name, old)))
	report := against(t, r, write(t, files()), "0.37.0")
	require.Equal(t, []string{"error K004"}, rules(report), report.Findings)
	require.Contains(t, report.Findings[0].Message, "capability:agent")
}

// A build from before the package named its SDK: the app's own parts are compared, and the rest is named.
func TestAnAppWithNoSDKIndexIsNotAPass(t *testing.T) {
	r := npm(t)
	old := without(without(build(t, "0.37.0", "0.37.0"), "package/dist/contract/app.json"), "package/dist/contract/sdk/")
	r.publish(t, "nightly", tarball(t, old))
	report := against(t, r, write(t, asking("0.37.0")), "nightly")
	require.Empty(t, rules(report), report.Findings)
	require.Equal(t, contract.VerifyUnverified, report.Verdict)
	require.Contains(t, report.Targets[0].NotCompared, "min_ide_version 0.37.0")
	require.Contains(t, strings.Join(report.Targets[0].NotCompared, " "), "sdk/manifest")
	require.Equal(t, contract.FitUnknown, report.Targets[0].Fit, "what was not compared is not said to fit")
}

// An app that cannot be had says nothing about the plugin: never a pass, and the check could not do what was asked.
func TestAnAppThatCannotBeHadIsNotKnown(t *testing.T) {
	good := build(t, "1.0.0", "1.0.0")
	whole := tarball(t, good)
	cases := map[string]struct {
		data []byte
		why  string
	}{
		"not published": {nil, "E404"},
		"cut short":     {whole[:len(whole)/2], "cannot be read"},
		// The tar inside is whole, and the end of the gzip stream around it is not.
		"no end of the stream": {whole[:len(whole)-4], "cannot be read"},
		// What the first mebibyte of it says is not what it says.
		"a manifest without end": {tarball(t, changed(good, "package/package.json",
			`{"name":"@omniviewdev/runtime","version":"1.0.0"}`+strings.Repeat(" ", 1<<20)+"not json")), "larger"},
		"no contract": {tarball(t, without(good, "package/dist/contract/")), "no contract index"},
		"another format": {
			tarball(t, changed(good, "package/dist/contract/index.json", `{"format":"x/v9"}`)), "cannot be read",
		},
		"app.json of junk":  {tarball(t, changed(good, "package/dist/contract/app.json", `{`)), "cannot be read"},
		"no sdk beside app": {tarball(t, without(good, "package/dist/contract/sdk/")), "cannot be read"},
		"another package": {tarball(t, changed(good, "package/package.json",
			`{"name":"left-pad","version":"1.0.0"}`)), "is not"},
		"another version": {tarball(t, changed(good, "package/package.json",
			`{"name":"@omniviewdev/runtime","version":"1.0.1"}`)), "is not"},
		"a path that climbs out": {tarball(t, changed(good, "package/dist/contract/../../../../../evil", "x")), "path"},
		"a link": {tarball(t, append(slices.Clone(good), member{
			name: "package/dist/contract/snapshots/x.json", kind: tar.TypeSymlink, link: "/etc/passwd",
		})), "not a plain file"},
		"a huge file": {tarball(t, append(slices.Clone(good), member{
			name: "package/dist/contract/snapshots/x.json", size: 1 << 26,
		})), "larger"},
		"a file twice": {tarball(t, append(slices.Clone(good), good[2])), "twice"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := npm(t)
			if tc.data != nil {
				r.publish(t, "1.0.0", tc.data)
			}
			report := against(t, r, write(t, files()), "1.0.0")
			require.Empty(t, rules(report), report.Findings)
			require.True(t, report.Incomplete(), "status 5")
			require.Equal(t, contract.VerifyUnverified, report.Verdict)
			require.Empty(t, report.Targets)
			reason := stage(t, report, plugincheck.StageContract).Reason
			require.Contains(t, reason, tc.why)
			require.Contains(t, reason, "1.0.0")
			require.NotContains(t, reason, "s3cret")
			require.Empty(t, r.held(t), "nothing is kept of what was refused")
			require.NoFileExists(t, filepath.Join(filepath.Dir(r.cache), "evil"))
		})
	}
}

func TestWithoutNpmAnAppIsNotKnown(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	report := check(t, plugincheck.Options{Dir: write(t, files()), Apps: []string{"nightly"}, CacheDir: t.TempDir()})
	require.True(t, report.Incomplete())
	require.Contains(t, stage(t, report, plugincheck.StageContract).Reason, "npm was not found")
}

func TestAnExactVersionIsKeptAndATagIsAskedEachTime(t *testing.T) {
	r := npm(t)
	r.publish(t, "0.37.0", tarball(t, build(t, "0.37.0", "0.37.0")))
	dir := write(t, files())
	against(t, r, dir, "0.37.0")
	report := against(t, r, dir, "0.37.0")
	require.Len(t, r.runs(t), 1, "a cached exact version starts no program")
	require.Equal(t, "cache", report.Targets[0].From)
	require.Equal(t, contract.VerifyPass, report.Verdict)

	r.publish(t, "nightly", tarball(t, build(t, "0.0.0-nightly.1", "0.37.0")))
	require.Equal(t, "@omniviewdev/runtime@0.0.0-nightly.1", against(t, r, dir, "nightly").Targets[0].App)
	r.publish(t, "nightly", tarball(t, build(t, "0.0.0-nightly.2", "0.37.0")))
	require.Equal(t, "@omniviewdev/runtime@0.0.0-nightly.2", against(t, r, dir, "nightly").Targets[0].App)
	// What a tag named is kept under its version.
	require.Equal(t, "cache", against(t, r, dir, "0.0.0-nightly.1").Targets[0].From)
	require.Len(t, r.runs(t), 3)
}

func TestAKeptAppThatIsDamagedIsFetchedAgain(t *testing.T) {
	r := npm(t)
	r.publish(t, "0.37.0", tarball(t, build(t, "0.37.0", "0.37.0")))
	dir := write(t, files())
	against(t, r, dir, "0.37.0")
	for _, name := range r.held(t) {
		if strings.HasSuffix(name, "0.37.0/index.json") {
			require.NoError(t, os.WriteFile(filepath.Join(r.cache, filepath.FromSlash(name)), []byte("{"), 0o600))
		}
	}
	report := against(t, r, dir, "0.37.0")
	require.Equal(t, contract.VerifyPass, report.Verdict, report.Stages)
	require.Len(t, r.runs(t), 2)
}

func TestTwoAppsAreTwoTargetsAndTheWorseOneDecides(t *testing.T) {
	r := npm(t)
	r.publish(t, "0.37.0", tarball(t, build(t, "0.37.0", "0.37.0")))
	r.publish(t, "0.36.5", tarball(t, build(t, "0.36.5", "0.36.5")))
	report := against(t, r, write(t, asking("0.37.0")), "0.37.0", "0.36.5", "0.37.0")
	require.Len(t, report.Targets, 2)
	require.Equal(t, []string{"error app.too-old"}, rules(report), report.Findings)
	require.Contains(t, report.Findings[0].Message, "0.36.5")
	require.Equal(t, contract.VerifyFail, report.Verdict)

	// One that cannot be had beside one that fits: what fits is said, and the check is not done.
	report = against(t, r, write(t, files()), "0.37.0", "9.9.9")
	require.Len(t, report.Targets, 1)
	require.True(t, report.Incomplete())
	require.Equal(t, contract.VerifyUnverified, report.Verdict)
}

func TestTwoRunsFillTheCacheAtOnce(t *testing.T) {
	r := npm(t)
	r.publish(t, "0.37.0", tarball(t, build(t, "0.37.0", "0.37.0")))
	dirs := []string{write(t, files()), write(t, files()), write(t, files())}
	reports := make([]plugincheck.Report, len(dirs))
	errs := make([]error, len(dirs))
	var running sync.WaitGroup
	for i := range dirs {
		running.Go(func() {
			reports[i], errs[i] = plugincheck.Run(context.Background(),
				plugincheck.Options{Dir: dirs[i], Apps: []string{"0.37.0"}, CacheDir: r.cache})
		})
	}
	running.Wait()
	for i := range dirs {
		require.NoError(t, errs[i])
		require.Equal(t, contract.VerifyPass, reports[i].Verdict, reports[i].Stages)
	}
	held := r.held(t)
	require.Len(t, held, 3, "one folder of one build and nothing left over: %v", held)
}

func TestWhatIsNoVersionAndNoTagIsRefused(t *testing.T) {
	for _, spec := range []string{
		// npm reads these as ranges, and gives the newest that matches.
		"x", "X", "x.x", "x.x.x", "v1", "v0.37", "v1.x", "v1.2.x", "v1.2.3", "v1.2.3beta",
		"", "file:../x", "https://example.com/x.tgz", "../x", "a b", "x@1", "1.0.0+build", "-h", "^1.0.0", "a;b",
	} {
		require.Error(t, plugincheck.CheckAppSpec(spec), "%q", spec)
	}
	for _, spec := range []string{
		"0.37.0", "0.36.1-feature-ui-next.1627.1", "nightly", "feature-ui-next", "latest", "vnext", "xyz",
		// They start as a range does, and are none.
		"v2-lts", "x.dev", "vxrelease", "v1.next",
	} {
		require.NoError(t, plugincheck.CheckAppSpec(spec), "%q", spec)
	}
	_, err := plugincheck.Run(context.Background(), plugincheck.Options{Dir: ".", Apps: []string{"../x"}})
	require.ErrorContains(t, err, "../x")
}

// installed puts the package of the members where pnpm would.
func installed(plugin map[string]string, members []member) map[string]string {
	for _, m := range members {
		if rest, ok := strings.CutPrefix(m.name, "package/"); ok {
			plugin["ui/node_modules/@omniviewdev/runtime/"+rest] = m.body
		}
	}
	return plugin
}

// said is the messages of the findings that say what was not compared.
func said(report plugincheck.Report) []string {
	out := []string{}
	for _, f := range report.Findings {
		if f.Rule == contract.RuleNoHost {
			out = append(out, f.Message)
		}
	}
	return out
}

// Without --app nothing goes to the network, and what an earlier --app kept changes nothing: the same folder gives
// the same report on every machine.
func TestWithoutAnAppNothingIsFetchedAndNothingKeptIsRead(t *testing.T) {
	r := npm(t)
	members := build(t, "0.37.0", "0.37.0")
	old := lacking(t, members[4].body, capabilities, "capability:agent")
	r.publish(t, "0.37.0", tarball(t, changed(members, members[4].name, old)))
	dir := write(t, asking("0.37.0"))
	line := "Not compared with 0.37.0, the min_ide_version; run with --app 0.37.0."
	without := func() {
		t.Helper()
		report := check(t, plugincheck.Options{Dir: dir, CacheDir: r.cache})
		require.Empty(t, rules(report), report.Findings)
		require.False(t, report.Incomplete())
		require.Empty(t, report.Targets)
		require.Equal(t, []string{line}, said(report))
	}

	without()
	require.Empty(t, r.runs(t), "no program is started")
	require.Empty(t, r.held(t), "and no folder is made")

	require.Equal(t, []string{"error K004"}, rules(against(t, r, dir, "0.37.0")))
	without()
	require.Len(t, r.runs(t), 1)
}

func TestAMinIDEVersionIsNotedBesideTheInstalledRuntime(t *testing.T) {
	r := npm(t)
	line := "Not compared with 9.0.0, the min_ide_version; run with --app 9.0.0."

	// A runtime from before the package said what it compares as.
	old := without(without(build(t, "0.37.0", "0.37.0"), "package/dist/contract/app.json"), "package/dist/contract/sdk/")
	report := check(t, plugincheck.Options{Dir: write(t, installed(asking("9.0.0"), old)), CacheDir: r.cache})
	require.Equal(t, "ui/node_modules", report.Targets[0].From)
	require.Contains(t, report.Targets[0].NotCompared, "min_ide_version 9.0.0")
	require.Equal(t, []string{line}, said(report))
	require.False(t, report.Incomplete())

	// An installed app that is older than the plugin asks for says nothing about it, and is no error.
	plugin := installed(asking("9.0.0"), build(t, "0.37.0", "0.37.0"))
	report = check(t, plugincheck.Options{Dir: write(t, plugin), CacheDir: r.cache})
	require.Empty(t, rules(report), report.Findings)
	require.Empty(t, report.Targets)
	require.Equal(t, []string{line}, said(report))
	require.Contains(t, stage(t, report, plugincheck.StageContract).Reason, "older than min_ide_version 9.0.0")
	require.Empty(t, r.runs(t))
}

// Only the files of a contract are written: a package cannot choose what else lands on the disk, or what an error
// message says of it.
func TestOnlyTheFilesOfAContractAreUnpacked(t *testing.T) {
	r := npm(t)
	members := build(t, "0.37.0", "0.37.0")
	for _, name := range []string{
		"snapshots/\x1b]0;owned\x07.json", "snapshots/" + strings.Repeat("a", 300) + ".json",
		strings.Repeat("d/", 40) + "x.json", "snapshots/deeper/x.json", "notes.txt",
	} {
		members = append(members, member{name: "package/dist/contract/" + name, body: "{}"})
	}
	members = append(members, member{name: "package/dist/contract/snapshots/host__kit@0.json", body: "{}"})
	r.publish(t, "0.37.0", tarball(t, members))
	report := against(t, r, write(t, files()), "0.37.0")
	require.Equal(t, contract.VerifyPass, report.Verdict, report.Stages)
	require.ElementsMatch(t, []string{
		"apps/0.37.0/index.json", "apps/0.37.0/app.json", "apps/0.37.0/snapshots/host__kit@0.json",
		"apps/0.37.0/sdk/pkg/contract/index.json",
	}, r.held(t))
}

// A row that cannot be believed makes the whole app unknown: it is not kept, and the check could not be done.
func TestAnAppWithARowThatCannotBeBelievedIsNotKnown(t *testing.T) {
	r := npm(t)
	members := build(t, "0.37.0", "0.37.0")
	bad := `{"format":"omniview.contract-index/v1","build":{"owner":"host","version":"0.37.0"},"surfaces":[` +
		`{"id":"nonsense","native":"x","revision":0,"kind":["ts"],"direction":"provided","items":[]}]}`
	r.publish(t, "0.37.0", tarball(t, changed(members, "package/dist/contract/index.json", bad)))
	report := against(t, r, write(t, files()), "0.37.0")
	require.True(t, report.Incomplete(), report.Findings)
	require.Contains(t, stage(t, report, plugincheck.StageContract).Reason, "cannot be read")
	require.Empty(t, r.held(t))
}

func TestACacheFolderWithABracketInItsNameWorks(t *testing.T) {
	r := npm(t)
	r.publish(t, "0.37.0", tarball(t, build(t, "0.37.0", "0.37.0")))
	r.cache = filepath.Join(r.cache, "a[b")
	require.Equal(t, contract.VerifyPass, against(t, r, write(t, files()), "0.37.0").Verdict)
}

// A run that was killed leaves its work folder; a later one removes it once it is a day old.
func TestWhatAKilledRunLeftIsRemovedAfterADay(t *testing.T) {
	r := npm(t)
	r.publish(t, "0.37.0", tarball(t, build(t, "0.37.0", "0.37.0")))
	old, fresh := filepath.Join(r.cache, "apps", ".tmp-old"), filepath.Join(r.cache, "apps", ".tmp-fresh")
	require.NoError(t, os.MkdirAll(old, 0o700))
	require.NoError(t, os.MkdirAll(fresh, 0o700))
	before := time.Now().Add(-25 * time.Hour)
	require.NoError(t, os.Chtimes(old, before, before))
	against(t, r, write(t, files()), "0.37.0")
	require.NoDirExists(t, old)
	require.DirExists(t, fresh)
}

// npm answers from its own cache when the registry cannot be reached, with what was there before. Each fetch has a
// cache of its own, so that what is not reached is not known.
func TestEachFetchHasAnNPMCacheOfItsOwn(t *testing.T) {
	r := npm(t)
	r.publish(t, "nightly", tarball(t, build(t, "0.0.0-nightly.1", "0.37.0")))
	against(t, r, write(t, files()), "nightly")
	require.Contains(t, r.runs(t)[0], "--cache=../npm-cache")
}

// A package whose build calls itself by another version than the package is not the build that was asked for.
func TestAPackageThatHoldsAnotherBuildIsNotKnown(t *testing.T) {
	good := build(t, "1.7.9", "0.37.0")
	for name, members := range map[string][]member{
		"the index": changed(good, "package/dist/contract/index.json", `{"format":"omniview.contract-index/v1",`+
			`"build":{"owner":"host","version":"1.7.8"},"surfaces":[]}`),
		"app.json": changed(good, "package/dist/contract/app.json", `{"version":"1.7.8","comparesAs":"0.37.0"}`),
	} {
		t.Run(name, func(t *testing.T) {
			r := npm(t)
			r.publish(t, "1.7.9", tarball(t, members))
			report := against(t, r, write(t, files()), "1.7.9")
			require.True(t, report.Incomplete(), report.Targets)
			require.Contains(t, stage(t, report, plugincheck.StageContract).Reason, "another build")
			require.Empty(t, r.held(t))

			// The same in ui/node_modules.
			report = check(t, plugincheck.Options{Dir: write(t, installed(files(), members)), CacheDir: r.cache})
			require.True(t, report.Incomplete(), report.Targets)
			require.Empty(t, report.Targets)
		})
	}

	// What was kept is held to the same.
	r := npm(t)
	r.publish(t, "1.7.9", tarball(t, good))
	dir := write(t, files())
	against(t, r, dir, "1.7.9")
	held := filepath.Join(r.cache, "apps", "1.7.9", "app.json")
	require.NoError(t, os.WriteFile(held, []byte(`{"version":"1.7.8","comparesAs":"0.37.0"}`), 0o600))
	require.Equal(t, "npm", against(t, r, dir, "1.7.9").Targets[0].From)
}
