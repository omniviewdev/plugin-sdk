package cli_test

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	xmodule "golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/templates"
)

// templateRuntime is the version of @omniviewdev/runtime that the template of a plugin's UI names.
func templateRuntime(t *testing.T) string {
	t.Helper()
	data, err := templates.UI.ReadFile("ui/ui/package.json")
	require.NoError(t, err)
	// Read by name: a struct tag would be taken for the retired manifest key of the same name.
	var manifest map[string]any
	require.NoError(t, json.Unmarshal(data, &manifest))
	dependencies, _ := manifest["dependencies"].(map[string]any)
	pin, ok := dependencies["@omniviewdev/runtime"].(string)
	require.True(t, ok, "the template names no @omniviewdev/runtime")
	return pin
}

// tree is what dir holds: each path with its content, a folder as "/", a link with its target.
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	found := map[string]string{}
	require.NoError(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		name, relErr := filepath.Rel(dir, p)
		require.NoError(t, relErr)
		name = filepath.ToSlash(name)
		switch {
		case d.IsDir():
			found[name] = "/"
		case d.Type()&fs.ModeSymlink != 0:
			target, linkErr := os.Readlink(p)
			require.NoError(t, linkErr)
			found[name] = "-> " + target
		default:
			data, readErr := os.ReadFile(p)
			require.NoError(t, readErr)
			found[name] = string(data)
		}
		return nil
	}))
	return found
}

func manifestOf(t *testing.T, folder string) config.PluginMeta {
	t.Helper()
	file, err := os.Open(filepath.Join(folder, "plugin.yaml"))
	require.NoError(t, err)
	defer file.Close()
	var meta config.PluginMeta
	require.NoError(t, meta.Load(file))
	require.NoError(t, meta.Validate())
	return meta
}

func TestNewLeavesNoStringOfTheTemplate(t *testing.T) {
	// 63 bytes is the longest id; true, null and 123 are ids that YAML would read as something else than text.
	for _, id := range []string{"a1", "x-ui", "a" + strings.Repeat("-b", 31), "true", "null", "123", "1e5"} {
		t.Run(id, func(t *testing.T) {
			t.Chdir(t.TempDir())
			status, out, diagnostics := run(t, "new", id, "--no-install")
			require.Zero(t, status, diagnostics)
			require.Contains(t, out, "Created "+id+"\n")
			files := tree(t, id)
			for name, content := range files {
				require.NotContains(t, content, "template-ui", name)
				require.NotContains(t, content, "Template UI", name)
			}
			require.Equal(t, id, manifestOf(t, id).ID)
			// Never the bare id, which for react or react-dom is a package that the app shares.
			require.Contains(t, files["ui/package.json"], `"name": "omniview-plugin-`+id+`"`)
			require.Contains(t, files["ui/src/extension.ts"], "definePlugin({ id: '"+id+"'")
			// The template's packages are of a stable release, so the plugin asks for the Omniview of that version.
			require.Equal(t, templateRuntime(t), manifestOf(t, id).MinIDEVersion)
			require.Contains(t, files, "ui/.gitignore")
		})
	}
}

func TestNewRefusesAnIDAndWritesNothing(t *testing.T) {
	long := "a" + strings.Repeat("b", 63)
	for _, id := range []string{"Notes", "a.b", "con", "omniview", "x", "a_b", "-a", "a/b", "..", "", long} {
		t.Run(id, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			status, _, diagnostics := run(t, "new", id, "--no-install")
			require.Equal(t, 2, status, diagnostics)
			require.Empty(t, tree(t, dir))
		})
	}
}

// A name goes into YAML, TypeScript and Markdown: what is let through is written so that each reads it as text.
func TestNewWritesAHostileNameAsText(t *testing.T) {
	for name, typescript := range map[string]string{
		`Ann's "notes": [1] # {a}`: `'Ann\'s "notes": [1] # {a}'`,
		"- not a list":             "'- not a list'",
		"null":                     "'null'",
		"Notes & *stars*":          "'Notes & *stars*'",
		"Näme ✓":                   "'Näme ✓'",
		"Template UI template-ui":  "'Template UI template-ui'",
	} {
		t.Run(name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			status, _, diagnostics := run(t, "new", "notes", "--name", name, "--no-install")
			require.Zero(t, status, diagnostics)
			require.Equal(t, name, manifestOf(t, "notes").Name)
			require.Contains(t, tree(t, "notes")["ui/src/entry.ts"], "plugin: { name: "+typescript+" }")
		})
	}
	refused := []string{"a<b", "a>b", `a\b`, "a\nb", "a\u2028b", "a\x1b[31m", "a\u202eb", " ", "", "a\xffb"}
	for _, name := range append(refused, strings.Repeat("a", 65)) {
		t.Run("refused "+name, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			status, _, diagnostics := run(t, "new", "notes", "--name="+name, "--no-install")
			require.Equal(t, 2, status, diagnostics)
			require.Empty(t, tree(t, dir))
		})
	}
}

func TestNewRefusesWhatIsAtTheName(t *testing.T) {
	for kind, put := range map[string]func(t *testing.T){
		"a file": func(t *testing.T) { require.NoError(t, os.WriteFile("x-ui", []byte("mine"), 0o600)) },
		"a full folder": func(t *testing.T) {
			require.NoError(t, os.Mkdir("x-ui", 0o700))
			require.NoError(t, os.WriteFile("x-ui/notes.txt", []byte("mine"), 0o600))
		},
		"an empty folder": func(t *testing.T) { require.NoError(t, os.Mkdir("x-ui", 0o700)) },
		"a link to a folder": func(t *testing.T) {
			require.NoError(t, os.Mkdir("elsewhere", 0o700))
			link(t, "elsewhere", "x-ui")
		},
		"a link to nothing": func(t *testing.T) { link(t, "nowhere", "x-ui") },
	} {
		for _, args := range [][]string{{"new", "x-ui"}, {"new", "x-ui", "--dir", "x-ui/"}} {
			// --dir takes a folder that is there and holds nothing of another's.
			if len(args) > 2 && kind == "an empty folder" {
				continue
			}
			t.Run(kind+" "+strings.Join(args[2:], " "), func(t *testing.T) {
				dir := t.TempDir()
				t.Chdir(dir)
				put(t)
				before := tree(t, dir)
				status, _, diagnostics := run(t, append(args, "--no-install")...)
				require.Equal(t, 1, status, diagnostics)
				require.Contains(t, diagnostics, "plugin_folder: x-ui ")
				require.Equal(t, before, tree(t, dir))
			})
		}
	}
}

func link(t *testing.T, target, name string) {
	t.Helper()
	if err := os.Symlink(target, name); err != nil {
		t.Skipf("cannot create a link: %v", err)
	}
}

func TestNewInAFreshRepositoryKeepsItsFiles(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	require.NoError(t, os.Mkdir(".git", 0o700))
	require.NoError(t, os.WriteFile(".git/HEAD", []byte("ref: refs/heads/main\n"), 0o600))
	require.NoError(t, os.WriteFile("README.md", []byte("my own readme"), 0o600))
	require.NoError(t, os.WriteFile("LICENSE", []byte("my licence"), 0o600))
	require.NoError(t, os.WriteFile(".gitignore", []byte("mine/\n"), 0o600))
	// What a desktop leaves in a folder it has shown.
	for _, left := range []string{".DS_Store", "Thumbs.db", "Desktop.ini"} {
		require.NoError(t, os.WriteFile(left, []byte("system"), 0o600))
	}

	status, out, diagnostics := run(t, "new", "notes", "--dir", ".", "--no-install")
	require.Zero(t, status, diagnostics)
	require.Contains(t, out, "kept .gitignore\nkept LICENSE\nkept README.md\n")
	files := tree(t, dir)
	require.Equal(t, "my own readme", files["README.md"])
	require.Equal(t, "my licence", files["LICENSE"])
	require.Equal(t, "mine/\n", files[".gitignore"])
	require.Equal(t, "notes", manifestOf(t, ".").ID)

	// A second run finds a folder that holds more.
	before := tree(t, dir)
	status, _, diagnostics = run(t, "new", "notes", "--dir", ".", "--no-install")
	require.Equal(t, 1, status)
	require.Contains(t, diagnostics, "holds plugin.yaml, ui;")
	require.Equal(t, before, tree(t, dir))
}

func TestNewMakesTheFolderOfDir(t *testing.T) {
	t.Chdir(t.TempDir())
	require.NoError(t, os.Mkdir("work", 0o700))
	status, out, diagnostics := run(t, "new", "notes", "--dir", "work/my notes", "--no-install")
	require.Zero(t, status, diagnostics)
	require.Contains(t, out, "Created work/my notes\n")
	cd := `  cd 'work/my notes/ui'`
	if runtime.GOOS == "windows" {
		cd = `  cd "work/my notes/ui"`
	}
	require.Contains(t, out, cd+"\n  pnpm install\n")
	require.Equal(t, "notes", manifestOf(t, "work/my notes").ID)
	require.Equal(t, "Notes", manifestOf(t, "work/my notes").Name)
}

// The printed cd line is pasted into a shell: it arrives in the folder, and runs nothing that the name holds.
func TestTheCdLineOfNewIsSafeToPaste(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the line is run by a POSIX shell here")
	}
	folders := []string{"a $(touch ran) b", "a `touch ran` \"b\"", "it's; touch ran", "-x", "~", "a*", "Näme"}
	for _, folder := range folders {
		t.Run(folder, func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			status, out, diagnostics := run(t, "new", "notes", "--dir="+folder, "--no-install")
			require.Zero(t, status, diagnostics)
			var line string
			for l := range strings.Lines(out) {
				if strings.HasPrefix(l, "  cd ") {
					line = strings.TrimSpace(l)
				}
			}
			require.NotEmpty(t, line, out)
			shell := exec.CommandContext(t.Context(), "/bin/sh", "-c", line+" && cat ../plugin.yaml")
			shell.Dir = dir
			said, err := shell.CombinedOutput()
			require.NoError(t, err, "%s: %s", line, said)
			require.Contains(t, string(said), "id: notes", line)
			require.NoFileExists(t, filepath.Join(dir, "ran"), line)
			require.NoFileExists(t, filepath.Join(dir, folder, "ui", "ran"), line)
		})
	}
}

func TestTwoRunsAtOnceOnOneNameOneWins(t *testing.T) {
	for _, args := range [][]string{{"new", "notes"}, {"new", "notes", "--dir", "."}} {
		t.Run(strings.Join(args[2:], " "), func(t *testing.T) {
			for range 20 {
				t.Chdir(t.TempDir())
				statuses := make(chan int)
				for range 2 {
					go func() {
						status, _, _ := run(t, append(args, "--no-install")...)
						statuses <- status
					}()
				}
				first, second := <-statuses, <-statuses
				require.ElementsMatch(t, []int{0}, winners(first, second), "statuses %d and %d", first, second)
				folder := "notes"
				if len(args) > 2 {
					folder = "."
				}
				require.Equal(t, "notes", manifestOf(t, folder).ID)
				require.FileExists(t, filepath.Join(folder, "ui", "src", "views.tsx"))
			}
		})
	}
}

func winners(statuses ...int) []int {
	var won []int
	for _, status := range statuses {
		if status == 0 {
			won = append(won, status)
		}
	}
	return won
}

// pnpm puts a script at the front of PATH that stands for pnpm.
func pnpm(t *testing.T, script string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in for pnpm is a shell script")
	}
	bin := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(bin, "pnpm"), []byte("#!/bin/sh\n"+script+"\n"), 0o700))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+"/bin"+string(os.PathListSeparator)+"/usr/bin")
}

func TestNewInstallsInTheUIFolderWithFixedArguments(t *testing.T) {
	pnpm(t, `echo "$@" > ran; pwd >> ran`)
	t.Chdir(t.TempDir())
	status, out, diagnostics := run(t, "new", "notes")
	require.Zero(t, status, diagnostics)
	ran := strings.Split(tree(t, "notes")["ui/ran"], "\n")
	require.Equal(t, "install --no-frozen-lockfile", ran[0])
	require.True(t, strings.HasSuffix(ran[1], "/notes/ui"), ran[1])
	require.NotContains(t, out, "pnpm install")
}

func TestNewKeepsTheFilesWhenTheInstallFails(t *testing.T) {
	pnpm(t, `printf '\033[31mERR_PNPM_NO\033[0m no such version\n::set-output name=x::y\r\n' >&2; exit 1`)
	t.Chdir(t.TempDir())
	status, out, diagnostics := run(t, "new", "notes")
	require.Equal(t, 5, status)
	require.Contains(t, out, "Created notes\n")
	require.Contains(t, diagnostics, "ERR_PNPM_NO no such version")
	require.NotContains(t, diagnostics, "\x1b")
	require.NotContains(t, diagnostics, "\r")
	require.Contains(t, diagnostics, "the files are kept. Run pnpm install in notes/ui")
	require.Equal(t, "notes", manifestOf(t, "notes").ID)
}

func TestNewWithoutPnpmKeepsTheFilesAndSaysWhatToRun(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	t.Chdir(t.TempDir())
	status, _, diagnostics := run(t, "new", "notes")
	require.Equal(t, 5, status)
	require.Contains(t, diagnostics, "pnpm was not found")
	require.Contains(t, diagnostics, "Run pnpm install in notes/ui")
	require.Equal(t, "notes", manifestOf(t, "notes").ID)
}

func TestNewResourceHoldsNoStringOfTheTemplate(t *testing.T) {
	for id, module := range map[string]string{"x-api": "", "true": "github.com/someone/true-notes"} {
		t.Run(id, func(t *testing.T) {
			t.Chdir(t.TempDir())
			args := []string{"new", id, "--kind", "resource", "--no-install", "--name", `Ann's "notes": API`}
			if module != "" {
				args = append(args, "--module", module)
			} else {
				module = "omniview.local/" + id
			}
			status, out, diagnostics := run(t, args...)
			require.Zero(t, status, diagnostics)
			require.Contains(t, out, "go mod tidy")
			files := tree(t, id)
			for name, content := range files {
				for _, left := range []string{"template-resource", "Template Resource", "template-ui", "Template UI"} {
					require.NotContains(t, content, left, name)
				}
			}
			meta := manifestOf(t, id)
			require.Equal(t, id, meta.ID)
			require.Equal(t, []string{"resource", "ui"}, meta.Capabilities)
			require.Equal(t, templateRuntime(t), meta.MinIDEVersion)
			// The commented example of what a plugin may add stays for its author.
			require.Contains(t, files["plugin.yaml"], "\n# exports:\n#   connections:\n")
			require.Contains(t, files["go.mod"], "module "+module+"\n")
			require.Contains(t, files["pkg/provider.go"], `pluginID = "`+id+`"`)
			require.Contains(t, files["ui/package.json"], `"name": "omniview-plugin-`+id+`"`)
			// A released SDK: never the version that a build of ov from a clone would call itself.
			requireLine := regexp.MustCompile(`require github\.com/omniviewdev/plugin-sdk (\S+)\n`)
			required := requireLine.FindStringSubmatch(files["go.mod"])
			require.NotNil(t, required, files["go.mod"])
			require.True(t, semver.IsValid(required[1]) && !xmodule.IsPseudoVersion(required[1]), required[1])
			require.NotContains(t, files, "go.mod.txt")
			require.NotContains(t, files, "ui/src/extension.ts")
		})
	}
}

// The README has the author make build/ and dist/ in the plugin folder: neither is to be committed.
func TestNewIgnoresWhatBuildingAndPackingMake(t *testing.T) {
	for _, kind := range []string{"ui", "resource"} {
		t.Run(kind, func(t *testing.T) {
			t.Chdir(t.TempDir())
			status, _, diagnostics := run(t, "new", "notes", "--kind", kind, "--no-install")
			require.Zero(t, status, diagnostics)
			require.Subset(t, strings.Split(tree(t, "notes")[".gitignore"], "\n"), []string{"build/", "dist/"})
		})
	}
}

// A go.work above the folder cannot list a plugin that was just made: go test and go build refuse it there.
func TestNewTurnsTheWorkspaceOffInTheGoCommandsItPrints(t *testing.T) {
	off := "GOWORK=off go test ./...\n"
	if runtime.GOOS == "windows" {
		off = "$env:GOWORK = 'off'\n  go test ./...\n"
	}
	for _, above := range []bool{true, false} {
		t.Run(fmt.Sprint("go.work above: ", above), func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			t.Setenv("GOWORK", "")
			require.NoError(t, os.Mkdir("plugins", 0o700))
			if above {
				require.NoError(t, os.WriteFile("go.work", []byte("go 1.26\n"), 0o600))
			}
			t.Chdir(filepath.Join(dir, "plugins"))
			status, out, diagnostics := run(t, "new", "notes", "--kind", "resource", "--no-install")
			require.Zero(t, status, diagnostics)
			readme := tree(t, "notes")["README.md"]
			if above {
				require.Contains(t, out, off)
				require.Contains(t, readme, "\nGOWORK=off go test ./...\n")
				require.Contains(t, readme, "\nGOWORK=off go build ")
			} else {
				require.Contains(t, out, "  go test ./...\n")
				require.NotContains(t, out+readme, "GOWORK")
			}
		})
	}
}

func TestNewRefusesAKindAndAModuleThatDoNotFit(t *testing.T) {
	for _, args := range [][]string{
		{"--kind", "theme"},
		{"--module", "github.com/a/b"},
		{"--kind", "resource", "--module", "has space"},
		{"--kind", "resource", "--module", ""},
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			dir := t.TempDir()
			t.Chdir(dir)
			status, _, diagnostics := run(t, append([]string{"new", "notes", "--no-install"}, args...)...)
			require.Equal(t, 2, status, diagnostics)
			require.Empty(t, tree(t, dir))
		})
	}
}

func TestNewResourceFetchesTheModulesAndThenThePackages(t *testing.T) {
	// The stand-in for go is found before pnpm's, and writes where each ran and with which workspace.
	pnpm(t, `echo "pnpm $@ $(basename "$PWD")" >> ../ran`)
	bin := strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0]
	require.NoError(t, os.WriteFile(filepath.Join(bin, "go"),
		[]byte("#!/bin/sh\necho \"go $@ $(basename \"$PWD\") GOWORK=$GOWORK\" >> ran\n"), 0o700))
	t.Chdir(t.TempDir())
	t.Setenv("GOWORK", "/somewhere/go.work")
	status, out, diagnostics := run(t, "new", "notes", "--kind", "resource")
	require.Zero(t, status, diagnostics)
	require.Equal(t, "go mod tidy notes GOWORK=off\npnpm install --no-frozen-lockfile ui\n", tree(t, "notes")["ran"])
	require.NotContains(t, out, "pnpm install")
}

func TestNewResourceKeepsTheFilesWhenGoFails(t *testing.T) {
	pnpm(t, `echo ran > ran`)
	bin := strings.Split(os.Getenv("PATH"), string(os.PathListSeparator))[0]
	goStub := []byte("#!/bin/sh\nprintf 'go: no module\\n\\tbecause\\n' >&2\nexit 1\n")
	require.NoError(t, os.WriteFile(filepath.Join(bin, "go"), goStub, 0o700))
	t.Chdir(t.TempDir())
	status, _, diagnostics := run(t, "new", "notes", "--kind", "resource")
	require.Equal(t, 5, status)
	// go indents its reasons with tabs.
	require.Contains(t, diagnostics, "   because\n")
	// Neither step has run.
	require.Contains(t, diagnostics, "Run go mod tidy in notes, then pnpm install in notes/ui")
	require.NotContains(t, tree(t, "notes"), "ui/ran")
	require.Equal(t, "notes", manifestOf(t, "notes").ID)
}
