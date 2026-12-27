//go:build unix

package plugincheck_test

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/plugincheck"
)

const manifest = `id: notes
version: 1.0.0
name: Notes
description: Keeps notes.
category: development
license: MIT
repository: https://github.com/example/notes
website: https://example.com
maintainers:
  - name: A
    email: a@example.com
icon_url: icon.svg
capabilities: [agent]
agent:
  instructions: agent/instructions.md
`

// files is a plugin with nothing to say about it. A test adds or changes what one rule is about.
func files() map[string]string {
	return map[string]string{
		"plugin.yaml":           manifest,
		"agent/instructions.md": "Keep notes short.\n",
		"icon.svg":              `<svg xmlns="http://www.w3.org/2000/svg"><rect width="1" height="1"/></svg>`,
		"README.md":             "# Notes\n\nKeeps notes.\n",
		"LICENSE":               "MIT\n",
	}
}

// uiFiles is a UI beside it, with its packages taken as installed.
func uiFiles(into map[string]string, scripts string) map[string]string {
	into["ui/package.json"] = `{
  "version": "1.0.0",
  "scripts": {` + scripts + `},
  "dependencies": {"@omniviewdev/kit": "1.0.0", "@omniviewdev/runtime": "1.0.0"}
}
`
	into["ui/pnpm-lock.yaml"] = "lockfileVersion: '9.0'\n"
	into["ui/node_modules/.modules.yaml"] = "{}\n"
	return into
}

func goFiles(into map[string]string, main string) map[string]string {
	into["go.mod"] = "module example.com/notes\n\ngo 1.26\n"
	into["pkg/main.go"] = main
	return into
}

const goMain = "package main\n\nfunc main() {}\n"

const allScripts = `"typecheck": "x", "test": "x", "build": "x"`

func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if body == "" {
			continue
		}
		path := filepath.Join(dir, filepath.FromSlash(name))
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(body), 0o600))
	}
	// The install is newer than what it was made from, however the files were written.
	installed := time.Now().Add(time.Minute)
	for name := range files {
		if strings.HasSuffix(name, ".modules.yaml") && files[name] != "" {
			require.NoError(t, os.Chtimes(filepath.Join(dir, filepath.FromSlash(name)), installed, installed))
		}
	}
	return dir
}

// fake puts a shell script in front of the program of that name.
func fake(t *testing.T, name, script string) {
	t.Helper()
	bin := t.TempDir()
	body := []byte("#!/bin/sh\n" + script + "\n")
	require.NoError(t, os.WriteFile(filepath.Join(bin, name), body, 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func check(t *testing.T, opts plugincheck.Options) plugincheck.Report {
	t.Helper()
	report, err := plugincheck.Run(context.Background(), opts)
	require.NoError(t, err)
	return report
}

func rules(report plugincheck.Report) []string {
	out := []string{}
	for _, f := range report.Findings {
		// That no app was compared is said of every plugin that has no runtime installed.
		if f.Rule != contract.RuleNoHost {
			out = append(out, string(f.Severity)+" "+f.Rule)
		}
	}
	return out
}

func stage(t *testing.T, report plugincheck.Report, name string) plugincheck.Stage {
	t.Helper()
	i := slices.IndexFunc(report.Stages, func(s plugincheck.Stage) bool { return s.Stage == name })
	require.GreaterOrEqual(t, i, 0, name)
	return report.Stages[i]
}

func TestAPluginWithNothingWrongHasNoFindingAndIsNotCalledAPass(t *testing.T) {
	report := check(t, plugincheck.Options{Dir: write(t, files()), Publish: true})
	require.Empty(t, rules(report))
	data, err := json.Marshal(report)
	require.NoError(t, err)
	require.NotContains(t, string(data), "null", "a list with nothing in it is a list")
	// No app was compared with.
	require.Equal(t, contract.VerifyUnverified, report.Verdict)
	require.False(t, report.Incomplete())
	require.Equal(t, plugincheck.StatePassed, stage(t, report, plugincheck.StageArchive).State)
	require.Equal(t, "archive", report.Sizes[0].Name)
	require.Equal(t, "notes", report.Subject.ID)
}

// The tests of either language may read the built UI, so both run after the build.
func TestTestsRunAfterTheUIIsBuilt(t *testing.T) {
	log := filepath.Join(t.TempDir(), "log")
	fake(t, "pnpm", `[ "$2" = build ] && sleep 1; echo "pnpm $2" >> `+log)
	fake(t, "go", `case "$1" in list) echo "example.com/notes/pkg|$PWD/pkg";; *) echo "go $1" >> `+log+`;; esac`)
	plugin := goFiles(uiFiles(files(), `"test": "x", "build": "x"`), goMain)
	check(t, plugincheck.Options{Dir: write(t, plugin)})
	data, err := os.ReadFile(log)
	require.NoError(t, err)
	said := string(data)
	built := strings.Index(said, "pnpm build")
	require.GreaterOrEqual(t, built, 0, said)
	require.Greater(t, strings.Index(said, "pnpm test"), built, said)
	require.Greater(t, strings.Index(said, "go test"), built, said)
}

// A newer fork than the SDK names is the author's own choice.
func TestANewerForkIsNoError(t *testing.T) {
	plugin := files()
	plugin["go.mod"] = "module example.com/notes\n\ngo 1.26\n\nrequire (\n\tgithub.com/omniviewdev/plugin-sdk v0.99.0\n" +
		"\tgoogle.golang.org/grpc v1.70.0\n)\n\nreplace github.com/omniviewdev/plugin-sdk => ./sdk\n" +
		"replace google.golang.org/grpc => github.com/omniviewdev/grpc-go v1.0.1\n"
	plugin["sdk/go.mod"] = "module github.com/omniviewdev/plugin-sdk\n\ngo 1.26\n\n" +
		"replace google.golang.org/grpc => github.com/omniviewdev/grpc-go v1.0.0\n"
	require.Empty(t, rules(check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})))
}

// A peer range says which versions a package works with, not which one is used.
func TestAPeerRangeIsNoSecondVersion(t *testing.T) {
	plugin := uiFiles(files(), "")
	plugin["ui/package.json"] = strings.Replace(plugin["ui/package.json"], `"dependencies"`,
		`"peerDependencies": {"@omniviewdev/kit": ">=0.0.0-0"}, "dependencies"`, 1)
	require.Empty(t, rules(check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})))
}

// The lockfile and the install of a workspace are at its root, however far up that is.
func TestAPluginInAWorkspaceUsesItsLockfile(t *testing.T) {
	said := filepath.Join(t.TempDir(), "said")
	fake(t, "pnpm", `echo "$@" >> `+said)
	mono := map[string]string{
		"pnpm-workspace.yaml": "packages: [\"plugins/*/ui\"]\n", "pnpm-lock.yaml": "lockfileVersion: '9.0'\n",
		"node_modules/.modules.yaml": "{}\n",
	}
	plugin := uiFiles(files(), allScripts)
	delete(plugin, "ui/pnpm-lock.yaml")
	delete(plugin, "ui/node_modules/.modules.yaml")
	plugin["ui/node_modules/.keep"] = "x"
	for name, body := range plugin {
		mono["plugins/p/"+name] = body
	}
	dir := filepath.Join(write(t, mono), "plugins", "p")
	report := check(t, plugincheck.Options{Dir: dir})
	require.Empty(t, rules(report), report.Findings)
	data, err := os.ReadFile(said)
	require.NoError(t, err)
	require.Equal(t, "run typecheck\nrun build\nrun test\n", string(data))
}

func TestAnUnreachedRegistryIsNotTheLockfilesFault(t *testing.T) {
	for _, message := range []string{
		"Failed to fetch metadata for pnpm", "error sending request: Connection refused (os error 61)",
		"dns error: no record",
	} {
		t.Run(message, func(t *testing.T) {
			fake(t, "pnpm", `echo "`+message+`" >&2; exit 1`)
			plugin := uiFiles(files(), allScripts)
			delete(plugin, "ui/node_modules/.modules.yaml")
			report := check(t, plugincheck.Options{Dir: write(t, plugin)})
			require.Empty(t, rules(report), report.Findings)
			require.True(t, report.Incomplete())
		})
	}
}

// Go takes the replace line that names the version over the one for every version.
func TestTheReplaceLineThatNamesTheVersionCounts(t *testing.T) {
	plugin := files()
	plugin["go.mod"] = "module example.com/notes\n\ngo 1.26\n\nrequire (\n\tgithub.com/omniviewdev/plugin-sdk v0.99.0\n" +
		"\tgoogle.golang.org/grpc v1.70.0\n)\n\nreplace github.com/omniviewdev/plugin-sdk => ./sdk\n" +
		"replace google.golang.org/grpc => github.com/omniviewdev/grpc-go v1.0.0\n" +
		"replace google.golang.org/grpc v1.70.0 => github.com/omniviewdev/grpc-go v0.9.0\n"
	plugin["sdk/go.mod"] = "module github.com/omniviewdev/plugin-sdk\n\ngo 1.26\n\n" +
		"replace google.golang.org/grpc => github.com/omniviewdev/grpc-go v1.0.0\n"
	report := check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})
	require.Equal(t, []string{"error go.replace"}, rules(report))
	require.Equal(t, 12, report.Findings[0].Line)
}

// GOFLAGS=-mod=mod lets the go command write go.mod; a check writes nothing of the author's.
func TestAGoModIsNotRewritten(t *testing.T) {
	plugin := goFiles(files(), goMain)
	// A requirement that the code does not use is marked indirect by a go command that may write.
	plugin["go.mod"] += "\nrequire example.com/unused v1.0.0\n\nreplace example.com/unused => ./unused\n"
	plugin["unused/go.mod"] = "module example.com/unused\n\ngo 1.26\n"
	plugin["pkg/main.go"] = "package main\n\nimport _ \"example.com/missing/x\"\n\nfunc main() {}\n"
	plugin["go.mod"] += "\nreplace example.com/missing => ./missing\n"
	plugin["missing/go.mod"] = "module example.com/missing\n\ngo 1.26\n"
	plugin["missing/x/x.go"] = "package x\n"
	dir := write(t, plugin)
	t.Setenv("GOFLAGS", "-mod=mod")
	check(t, plugincheck.Options{Dir: dir})
	after, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	require.NoError(t, err)
	require.Equal(t, plugin["go.mod"], string(after))
}

// A build that writes nothing leaves what an earlier one wrote, which says nothing of the source.
func TestAnOldBuildIsNotPackedAsTheNewOne(t *testing.T) {
	fake(t, "pnpm", "exit 0")
	plugin := uiFiles(files(), allScripts)
	plugin["plugin.yaml"] = strings.Replace(manifest, "[agent]", "[agent, ui]", 1)
	plugin["ui/dist/ui-facts.json"] = "{}"
	dir := write(t, plugin)
	old := time.Now().Add(-time.Hour)
	require.NoError(t, os.Chtimes(filepath.Join(dir, "ui", "dist", "ui-facts.json"), old, old))
	report := check(t, plugincheck.Options{Dir: dir})
	require.Contains(t, rules(report), "error ui.build", report.Findings)
	require.Equal(t, plugincheck.StateNotRun, stage(t, report, plugincheck.StageArchive).State)
}

// An icon that the UI build writes is in no source folder: the archive stage is what can miss it.
func TestAnIconThatTheUIBuildWritesIsNotCalledMissing(t *testing.T) {
	plugin := uiFiles(files(), "")
	delete(plugin, "icon.svg")
	plugin["plugin.yaml"] = strings.NewReplacer("[agent]", "[agent, ui]", "icon.svg", "assets/icon.svg").Replace(manifest)
	report := check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})
	require.Equal(t, []string{"warning publish.no-backend"}, rules(report), report.Findings)
}

// pack refuses a data-only plugin with a file of a kind that such an archive does not hold.
func TestQuickRefusesWhatADataOnlyArchiveDoesNotHold(t *testing.T) {
	plugin := files()
	plugin["plugin.yaml"] = strings.Replace(manifest, "icon.svg", "bin/icon.svg", 1)
	plugin["bin/icon.svg"] = plugin["icon.svg"]
	report := check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})
	require.Len(t, rules(report), 1, report.Findings)
	require.Equal(t, contract.SeverityError, report.Findings[0].Severity)
}

// What cannot be read is not the same as what is not there.
func TestWhatCannotBeReadIsSaid(t *testing.T) {
	t.Run("go.mod", func(t *testing.T) {
		dir := write(t, files())
		require.NoError(t, os.Mkdir(filepath.Join(dir, "go.mod"), 0o700))
		report := check(t, plugincheck.Options{Dir: dir, Quick: true})
		require.Equal(t, []string{"error go.replace"}, rules(report), report.Findings)
	})
	t.Run("ui", func(t *testing.T) {
		dir := write(t, uiFiles(files(), ""))
		require.NoError(t, os.Chmod(filepath.Join(dir, "ui"), 0))
		t.Cleanup(func() { _ = os.Chmod(filepath.Join(dir, "ui"), 0o700) })
		report := check(t, plugincheck.Options{Dir: dir, Quick: true})
		require.Contains(t, rules(report), "error ui.build", report.Findings)
	})
}

func TestAFileNamedUIIsNoUI(t *testing.T) {
	plugin := files()
	plugin["ui"] = "not a folder\n"
	require.Empty(t, rules(check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})))
}

// A word in the build script is not a run of the typecheck script.
func TestOnlyABuildThatRunsTheTypecheckLeavesItOut(t *testing.T) {
	said := filepath.Join(t.TempDir(), "said")
	fake(t, "pnpm", `echo "$2" >> `+said)
	for build, want := range map[string]string{
		"vite build --mode typecheck":            "typecheck\nbuild\ntest\n",
		"pnpm run typecheck && vite build":       "build\ntest\n",
		"pnpm typecheck; vite build":             "build\ntest\n",
		"pnpm run typecheck:views && vite build": "typecheck\nbuild\ntest\n",
	} {
		require.NoError(t, os.RemoveAll(said))
		scripts := `"typecheck": "x", "test": "x", "build": "` + build + `"`
		check(t, plugincheck.Options{Dir: write(t, uiFiles(files(), scripts))})
		data, err := os.ReadFile(said)
		require.NoError(t, err)
		require.Equal(t, want, string(data), build)
	}
}

// A program that cannot be started has said nothing about the plugin.
func TestAProgramThatCannotBeStartedIsNotRunWithItsReason(t *testing.T) {
	bin := t.TempDir()
	body := []byte("#!/nowhere/sh\n")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "pnpm"), body, 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	report := check(t, plugincheck.Options{Dir: write(t, uiFiles(files(), allScripts))})
	require.Empty(t, rules(report), report.Findings)
	require.True(t, report.Incomplete())
	require.Contains(t, stage(t, report, plugincheck.StageUI).Reason, "could not be started")
}

// Each rule that needs no program: its change makes that finding and no other.
func TestEachRuleOfTheFilesFiresAlone(t *testing.T) {
	set := func(name, body string) func(map[string]string) {
		return func(f map[string]string) { f[name] = body }
	}
	in := func(old, replacement string) func(map[string]string) {
		return func(f map[string]string) { f["plugin.yaml"] = strings.Replace(f["plugin.yaml"], old, replacement, 1) }
	}
	withUI := func(change func(map[string]string)) func(map[string]string) {
		return func(f map[string]string) { uiFiles(f, ""); change(f) }
	}
	sdk := func(replace string) func(map[string]string) {
		return func(f map[string]string) {
			f["go.mod"] = "module example.com/notes\n\ngo 1.26\n\nrequire (\n\tgithub.com/omniviewdev/plugin-sdk v0.99.0\n" +
				"\tgoogle.golang.org/grpc v1.70.0\n)\n\nreplace github.com/omniviewdev/plugin-sdk => ./sdk\n" + replace
			f["sdk/go.mod"] = "module github.com/omniviewdev/plugin-sdk\n\ngo 1.26\n\n" +
				"replace google.golang.org/grpc => github.com/omniviewdev/grpc-go v1.0.0\n"
		}
	}
	cases := map[string]struct {
		change func(map[string]string)
		want   string
		line   int
	}{
		"no manifest":    {set("plugin.yaml", ""), "error manifest.invalid", 0},
		"an unknown key": {in("name: Notes", "naem: Notes"), "error manifest.invalid", 3},
		"not yaml":       {set("plugin.yaml", "id: [\n"), "error manifest.invalid", 1},
		"a data file":    {set("agent/instructions.md", ""), "error K010", 0},
		"a backend and no main": {func(f map[string]string) {
			f["plugin.yaml"] = strings.Replace(f["plugin.yaml"], "[agent]", "[agent, resource]", 1)
		}, "error entry.missing", 0},
		"packages that differ": {withUI(func(f map[string]string) {
			f["ui/package.json"] = strings.Replace(f["ui/package.json"], `runtime": "1.0.0"`, `runtime": "1.1.0"`, 1)
		}), "error ui.versions", 4},
		"no lockfile": {withUI(set("ui/pnpm-lock.yaml", "")), "error ui.lock", 0},
		"another version": {withUI(func(f map[string]string) {
			f["ui/package.json"] = strings.Replace(f["ui/package.json"], `"version": "1.0.0"`, `"version": "2.0.0"`, 1)
		}), "warning version.mismatch", 2},
		"a fork line missing": {sdk(""), "error go.replace", 7},
		"a fork line of another version": {sdk("replace google.golang.org/grpc => github.com/omniviewdev/grpc-go v0.9.0\n"),
			"error go.replace", 11},
		"no website": {in("website: https://example.com\n", ""), "error publish.missing", 0},
		"a repository elsewhere": {in("https://github.com/example/notes", "https://gitlab.com/example/notes"),
			"error publish.repository", 0},
		"no readme":                {set("README.md", ""), "error publish.readme", 0},
		"a readme that is no text": {set("README.md", "a\x00b"), "error publish.readme", 0},
		"no licence":               {set("LICENSE", ""), "error publish.licence", 0},
		"no icon":                  {in("icon_url: icon.svg\n", ""), "error publish.icon", 0},
		"template words": {
			in("Keeps notes.", "A plugin with one page and one tab."), "error publish.placeholder", 0,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			plugin := files()
			tc.change(plugin)
			report := check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true, Publish: true})
			require.Equal(t, []string{tc.want}, rules(report), report.Findings)
			require.Equal(t, tc.line, report.Findings[0].Line, report.Findings[0].Message)
			require.NotEmpty(t, report.Findings[0].Hint)
		})
	}
}

func TestAPluginOfOnlyUICannotBePublishedYet(t *testing.T) {
	plugin := uiFiles(files(), "")
	plugin["plugin.yaml"] = strings.Replace(manifest, "[agent]", "[agent, ui]", 1)
	report := check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})
	require.Equal(t, []string{"warning publish.no-backend"}, rules(report))
	require.Equal(t, contract.VerifyUnverified, report.Verdict)
}

// The forks are compared only when the replace lines of the SDK can be read, and that is said.
func TestForkLinesThatCannotBeComparedAreSaid(t *testing.T) {
	t.Setenv("GOMODCACHE", t.TempDir())
	plugin := files()
	plugin["go.mod"] = "module example.com/notes\n\ngo 1.26\n\nrequire github.com/omniviewdev/plugin-sdk v0.99.0\n"
	report := check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})
	require.Equal(t, []string{"info go.replace"}, rules(report))
}

func TestQuickStartsNoProgram(t *testing.T) {
	started := filepath.Join(t.TempDir(), "started")
	fake(t, "go", "touch "+started)
	fake(t, "pnpm", "touch "+started)
	plugin := goFiles(uiFiles(files(), `"build": "x", "test": "x", "typecheck": "x"`), goMain)
	report := check(t, plugincheck.Options{Dir: write(t, plugin), Quick: true})
	require.NoFileExists(t, started)
	require.Equal(t, []string{"manifest", "versions", "publish"},
		[]string{report.Stages[0].Stage, report.Stages[1].Stage, report.Stages[2].Stage})
}

func TestTheGoToolsFindingsHaveFileAndLine(t *testing.T) {
	cases := map[string]struct {
		file, body, want string
		line             int
	}{
		"build": {"pkg/main.go", "package main\n\nfunc main() {\n\tnope()\n}\n", "error go.build", 4},
		"vet": {
			"pkg/main.go",
			"package main\n\nimport \"fmt\"\n\nfunc main() {\n\tfmt.Printf(\"%d\", \"x\")\n}\n", "error go.vet", 6,
		},
		"test": {
			"pkg/main_test.go",
			"package main\n\nimport \"testing\"\n\nfunc TestIt(t *testing.T) {\n\tt.Error(\"no\")\n}\n", "error go.test", 6,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			plugin := goFiles(files(), goMain)
			plugin[tc.file] = tc.body
			// A linked folder is built with no workspace file, whatever the author's shell says.
			t.Setenv("GOWORK", "/nowhere/go.work")
			report := check(t, plugincheck.Options{Dir: write(t, plugin)})
			// vet says what the test build would, and finds what a test of a wrong call would not.
			require.Contains(t, rules(report), tc.want, report.Findings)
			i := slices.IndexFunc(report.Findings, func(f contract.Finding) bool { return f.Rule == tc.want[6:] })
			require.Equal(t, tc.file, report.Findings[i].File)
			require.Equal(t, tc.line, report.Findings[i].Line)
			require.Equal(t, contract.VerifyFail, report.Verdict)
		})
	}
}

func TestABackendWithNoMainPackageIsOneFinding(t *testing.T) {
	for name, plugin := range map[string]map[string]string{
		"no Go at all": files(), "a module": goFiles(files(), "package other\n"),
	} {
		t.Run(name, func(t *testing.T) {
			plugin["plugin.yaml"] = strings.Replace(manifest, "[agent]", "[agent, resource]", 1)
			report := check(t, plugincheck.Options{Dir: write(t, plugin)})
			require.Equal(t, []string{"error entry.missing"}, rules(report), report.Findings)
		})
	}
}

// go list leaves out a main package that is for another system, or in a module of its own: the build must still say it.
func TestABackendThatIsNotBuiltNeverExitsClean(t *testing.T) {
	for name, change := range map[string]func(map[string]string){
		"another system": func(f map[string]string) { f["pkg/main.go"] = "//go:build plan9\n\n" + goMain },
		"its own module": func(f map[string]string) { f["pkg/go.mod"] = "module other\n\ngo 1.26\n" },
	} {
		t.Run(name, func(t *testing.T) {
			plugin := goFiles(files(), goMain)
			plugin["plugin.yaml"] = strings.Replace(manifest, "[agent]", "[agent, resource]", 1)
			change(plugin)
			report := check(t, plugincheck.Options{Dir: write(t, plugin)})
			require.Contains(t, rules(report), "error go.build", report.Findings)
			require.Equal(t, contract.VerifyFail, report.Verdict)
		})
	}
}

// --quick is what one runs on a folder one does not trust.
func TestASpecialFileInPkgCannotHoldTheCheck(t *testing.T) {
	for name, create := range map[string]func(path string) error{
		"a pipe":             func(path string) error { return syscall.Mkfifo(path, 0o600) },
		"a link to no end":   func(path string) error { return os.Symlink("/dev/zero", path) },
		"a folder of a name": func(path string) error { return os.Mkdir(path, 0o700) },
	} {
		t.Run(name, func(t *testing.T) {
			plugin := files()
			plugin["plugin.yaml"] = strings.Replace(manifest, "[agent]", "[agent, resource]", 1)
			dir := write(t, plugin)
			require.NoError(t, os.Mkdir(filepath.Join(dir, "pkg"), 0o700))
			require.NoError(t, create(filepath.Join(dir, "pkg", "main.go")))
			done := runQuick(t, dir)
			select {
			case <-done:
			case <-time.After(10 * time.Second):
				t.Fatal("the check still reads")
			}
		})
	}
}

func runQuick(t *testing.T, dir string) <-chan struct{} {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = plugincheck.Run(context.Background(), plugincheck.Options{Dir: dir, Quick: true})
	}()
	return done
}

// A folder whose name a pattern would read as a set is a folder like another.
func TestAFolderWithBracketsInItsName(t *testing.T) {
	plugin := goFiles(files(), goMain)
	plugin["plugin.yaml"] = strings.Replace(manifest, "[agent]", "[agent, resource]", 1)
	dir := filepath.Join(t.TempDir(), "[x]")
	require.NoError(t, os.CopyFS(dir, os.DirFS(write(t, plugin))))
	require.NotContains(t, rules(check(t, plugincheck.Options{Dir: dir, Quick: true})), "error entry.missing")
}

// With `ignore ./pkg` go list names nothing and go build still builds it: vet and the tests are not to be left out.
func TestAPackageThatGoListLeavesOutIsStillTested(t *testing.T) {
	plugin := goFiles(files(), goMain)
	plugin["go.mod"] += "\nignore ./pkg\n"
	plugin["pkg/main_test.go"] = "package main\n\nimport \"testing\"\n\nfunc TestIt(t *testing.T) { t.Error(\"no\") }\n"
	require.Contains(t, rules(check(t, plugincheck.Options{Dir: write(t, plugin)})), "error go.test")
}

// Someone sets GOTMPDIR because programs may not run in the usual temporary folder.
func TestGoBuildsInsideTheAuthorsGOTMPDIR(t *testing.T) {
	own := t.TempDir()
	said := filepath.Join(t.TempDir(), "said")
	fake(t, "go", `echo "$GOTMPDIR" > `+said+`; exit 1`)
	dir := write(t, goFiles(files(), goMain))
	t.Setenv("GOTMPDIR", own)
	check(t, plugincheck.Options{Dir: dir})
	data, err := os.ReadFile(said)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(string(data), own+string(os.PathSeparator)+"ov-check-"), string(data))
	left, err := os.ReadDir(own)
	require.NoError(t, err)
	require.Empty(t, left)
}

// What go builds in is the check's own folder, which goes with it also when go is killed.
func TestGoBuildsInTheChecksFolder(t *testing.T) {
	said := filepath.Join(t.TempDir(), "said")
	fake(t, "go", `echo "$GOTMPDIR" > `+said+`; exit 1`)
	check(t, plugincheck.Options{Dir: write(t, goFiles(files(), goMain))})
	data, err := os.ReadFile(said)
	require.NoError(t, err)
	require.Contains(t, string(data), "ov-check-")
	require.NoDirExists(t, strings.TrimSpace(string(data)))
}

func TestAFloodOfErrorsIsCountedOnceAndStaysShort(t *testing.T) {
	fake(t, "pnpm", `[ "$2" = typecheck ] || exit 0; i=0
	while [ $i -lt 5000 ]; do echo "src/a.ts($i,1): error TS1: x"; i=$((i+1)); done; exit 1`)
	began := time.Now()
	report := check(t, plugincheck.Options{Dir: write(t, uiFiles(files(), allScripts))})
	require.Less(t, time.Since(began), 30*time.Second)
	require.Len(t, report.Findings, 100)
	require.Equal(t, "At least 902 more findings are not listed.", report.Findings[99].Message)
}

// A UI that nothing type-checks or tests has not passed either.
func TestAUIWithNoTestOrTypecheckScriptIsSaid(t *testing.T) {
	fake(t, "pnpm", "exit 0")
	report := check(t, plugincheck.Options{Dir: write(t, uiFiles(files(), `"build": "vite build"`))})
	require.ElementsMatch(t, []string{"warning ui.type", "warning ui.test"}, rules(report))
}

// Both builds run, so that one run says all.
func TestABrokenBuildOfEachIsBothSaid(t *testing.T) {
	fake(t, "pnpm", `[ "$2" = typecheck ] || exit 0; echo "src/a.ts(3,1): error TS1005: ';' expected."; exit 1`)
	plugin := goFiles(uiFiles(files(), allScripts), "package main\n\nfunc main() {\n\tnope()\n}\n")
	report := check(t, plugincheck.Options{Dir: write(t, plugin)})
	require.Equal(t, []string{"error go.build", "error ui.type"}, rules(report))
	require.Equal(t, plugincheck.StateFailed, stage(t, report, plugincheck.StageGo).State)
	require.Equal(t, plugincheck.StateFailed, stage(t, report, plugincheck.StageUI).State)
}

func TestAPackageJSONThatCannotBeReadIsSaidAndNoUIIsNotClaimed(t *testing.T) {
	plugin := uiFiles(files(), "")
	plugin["ui/package.json"] = "{"
	report := check(t, plugincheck.Options{Dir: write(t, plugin)})
	require.Equal(t, []string{"error ui.build"}, rules(report))
	require.Empty(t, stage(t, report, plugincheck.StageUI).Reason)
}

func TestEachScriptThatFailsUnreadHasOneFinding(t *testing.T) {
	for script, want := range map[string]string{
		"typecheck": "error ui.type", "test": "error ui.test", "build": "error ui.build",
	} {
		t.Run(script, func(t *testing.T) {
			fake(t, "pnpm", `[ "$2" = `+script+` ] || exit 0; for i in $(seq 1 50); do echo "line $i"; done; exit 1`)
			report := check(t, plugincheck.Options{Dir: write(t, uiFiles(files(), allScripts))})
			require.Equal(t, []string{want}, rules(report))
			require.Contains(t, report.Findings[0].Message, "line 50")
			require.NotContains(t, report.Findings[0].Message, "line 30\n")
		})
	}
}

func TestAGoCommandThatFailsUnreadHasOneFinding(t *testing.T) {
	fake(t, "go", `case "$1" in list) echo "example.com/notes/pkg|$PWD/pkg";;
	*) echo "something odd" >&2; exit 1;; esac`)
	report := check(t, plugincheck.Options{Dir: write(t, goFiles(files(), goMain))})
	require.Equal(t, []string{"error go.build"}, rules(report))
	require.Contains(t, report.Findings[0].Message, "something odd")
}

func TestNoNetworkIsNotTheFaultOfThePlugin(t *testing.T) {
	fake(t, "pnpm", `echo "ERR_PNPM_META_FETCH_FAIL GET https://registry.npmjs.org/x failed" ; exit 1`)
	fake(t, "go", `echo "go: example.com/x@v1: Get https://proxy.golang.org: dial tcp: lookup: no such host" >&2; exit 1`)
	plugin := goFiles(uiFiles(files(), `"test": "x"`), goMain)
	delete(plugin, "ui/node_modules/.modules.yaml")
	report := check(t, plugincheck.Options{Dir: write(t, plugin)})
	require.Empty(t, rules(report), report.Findings)
	require.True(t, report.Incomplete())
	require.Equal(t, contract.VerifyUnverified, report.Verdict)
	for _, name := range []string{plugincheck.StageGo, plugincheck.StageUI} {
		require.Equal(t, plugincheck.StateNotRun, stage(t, report, name).State, name)
	}
}

func TestAMissingProgramIsNotRunAndNeverAPass(t *testing.T) {
	plugin := goFiles(uiFiles(files(), `"test": "x"`), goMain)
	dir := write(t, plugin)
	t.Setenv("PATH", t.TempDir())
	report := check(t, plugincheck.Options{Dir: dir})
	require.True(t, report.Incomplete())
	require.Equal(t, "go was not found", stage(t, report, plugincheck.StageGo).Reason)
	require.Contains(t, stage(t, report, plugincheck.StageUI).Reason, "was not found")
}

// The packages are installed only when they are missing or behind, and only from a lockfile.
func TestAnInstallIsFromTheLockfileAndOnlyWhenNeeded(t *testing.T) {
	said := filepath.Join(t.TempDir(), "said")
	fake(t, "pnpm", `echo "$@" >> `+said)
	calls := func(change func(dir string), plugin map[string]string) string {
		require.NoError(t, os.RemoveAll(said))
		dir := write(t, plugin)
		change(dir)
		check(t, plugincheck.Options{Dir: dir})
		data, _ := os.ReadFile(said)
		return string(data)
	}
	keep := func(string) {}
	require.Equal(t, "run test\n", calls(keep, uiFiles(files(), `"test": "x"`)))
	later := func(dir string) {
		at := time.Now().Add(time.Hour)
		require.NoError(t, os.Chtimes(filepath.Join(dir, "ui", "pnpm-lock.yaml"), at, at))
	}
	require.Equal(t, "install --frozen-lockfile\nrun test\n", calls(later, uiFiles(files(), `"test": "x"`)))
	without := uiFiles(files(), `"test": "x"`)
	delete(without, "ui/pnpm-lock.yaml")
	delete(without, "ui/node_modules/.modules.yaml")
	require.Empty(t, calls(keep, without))
}

func TestAPageThatNoTestAdmitsIsAWarning(t *testing.T) {
	fake(t, "pnpm", "exit 0")
	plugin := uiFiles(files(), allScripts)
	plugin["ui/src/entry.ts"] = "export default {}\n"
	require.Equal(t, []string{"warning ui.no-admission"}, rules(check(t, plugincheck.Options{Dir: write(t, plugin)})))
	plugin["ui/src/entry.test.ts"] = "admit(entry, id)\n"
	require.Empty(t, rules(check(t, plugincheck.Options{Dir: write(t, plugin)})))
}

func TestAManifestThatChangesWhileItIsCheckedIsSaid(t *testing.T) {
	fake(t, "pnpm", `[ "$2" != test ] || echo "# edited" >> ../plugin.yaml`)
	report := check(t, plugincheck.Options{Dir: write(t, uiFiles(files(), allScripts))})
	require.Equal(t, []string{"error archive.changed"}, rules(report))
}

// A program that does not end, or writes without end, is ended with all that it started.
func TestAProgramCannotHoldTheCheck(t *testing.T) {
	for name, tc := range map[string]struct{ script, why string }{
		"it hangs":        {"sleep 60", "did not end within"},
		"it writes a lot": {"yes 0123456789012345678901234567890123456789", "wrote more than a check reads"},
	} {
		t.Run(name, func(t *testing.T) {
			pid := filepath.Join(t.TempDir(), "pid")
			fake(t, "pnpm", "sleep 60 &\necho $! > "+pid+"\n"+tc.script)
			dir := write(t, uiFiles(files(), `"test": "x"`))
			began := time.Now()
			report := check(t, plugincheck.Options{Dir: dir, Timeout: 3 * time.Second})
			require.Less(t, time.Since(began), 30*time.Second)
			require.Contains(t, stage(t, report, plugincheck.StageUI).Reason, tc.why)
			require.True(t, report.Incomplete())
			ended(t, pid)
		})
	}
}

// What a program left running is ended when the program ends.
func TestWhatAProgramStartedEndsWithIt(t *testing.T) {
	pid := filepath.Join(t.TempDir(), "pid")
	fake(t, "pnpm", "sleep 60 &\necho $! > "+pid)
	began := time.Now()
	check(t, plugincheck.Options{Dir: write(t, uiFiles(files(), `"test": "x"`))})
	require.Less(t, time.Since(began), 30*time.Second)
	ended(t, pid)
}

func ended(t *testing.T, pidFile string) {
	t.Helper()
	data, err := os.ReadFile(pidFile)
	require.NoError(t, err)
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	require.NoError(t, err)
	require.Eventually(t, func() bool { return syscall.Kill(pid, 0) != nil }, 5*time.Second, 10*time.Millisecond)
}

func TestAnInterruptEndsTheCheckAndLeavesNoFolder(t *testing.T) {
	temp := t.TempDir()
	pid := filepath.Join(t.TempDir(), "pid")
	fake(t, "pnpm", "sleep 60 &\necho $! > "+pid+"\nwait")
	dir := write(t, uiFiles(files(), `"test": "x"`))
	t.Setenv("TMPDIR", temp)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		for {
			if data, err := os.ReadFile(pid); err == nil && len(data) > 0 {
				cancel()
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	began := time.Now()
	_, err := plugincheck.Run(ctx, plugincheck.Options{Dir: dir})
	require.ErrorIs(t, err, context.Canceled)
	require.Less(t, time.Since(began), 10*time.Second)
	left, err := os.ReadDir(temp)
	require.NoError(t, err)
	require.Empty(t, left)
	ended(t, pid)
}

// What a program writes reaches neither a terminal nor a CI runner as a command, in the report or with Output.
func TestAHostileProgramCannotDriveTheTerminalOrTheRunner(t *testing.T) {
	fake(t, "pnpm", `printf '\033]0;pwned\007\033[2J::error::fake\n##[error]fake\n'
	printf 'src/a.ts(1,1): error TS1: \033[31m::stop-commands::x\r\n'; exit 1`)
	var shown bytes.Buffer
	report := check(t, plugincheck.Options{Dir: write(t, uiFiles(files(), `"test": "x"`)), Output: &shown})
	require.Contains(t, shown.String(), "stop-commands")
	texts := []string{shown.String()}
	for _, f := range report.Findings {
		texts = append(texts, f.Message, f.File)
	}
	for _, text := range texts {
		require.NotContains(t, text, "\x1b")
		require.NotContains(t, text, "\x07")
		require.NotContains(t, text, "\r")
		require.NotContains(t, text, "##[")
		for _, line := range strings.Split(text, "\n") {
			require.False(t, strings.HasPrefix(strings.TrimSpace(line), "::"), line)
		}
	}
}
