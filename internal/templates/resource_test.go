package templates_test

import (
	"os"
	"slices"
	"strings"
	"testing"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"
)

func goMod(t *testing.T, path string) *modfile.File {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := modfile.Parse(path, data, nil)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}

func isRelease(version string) bool {
	return semver.IsValid(version) && !module.IsPseudoVersion(version) && !strings.HasPrefix(version, "v0.0.0")
}

func replaces(file *modfile.File) []string {
	var out []string
	for _, r := range file.Replace {
		out = append(out, r.Old.Path+" => "+r.New.Path+" "+r.New.Version)
	}
	slices.Sort(out)
	return out
}

// Go does not take over the replacements of a dependency, so a new plugin names those of the SDK itself.
func TestTheGoModOfTheResourceTemplateHasTheReplaceLinesOfTheSDK(t *testing.T) {
	sdk, template := goMod(t, "../../go.mod"), goMod(t, "../../templates/resource/go.mod.txt")
	if got, want := replaces(template), replaces(sdk); !slices.Equal(got, want) {
		t.Fatalf("templates/resource/go.mod.txt replaces %q and the SDK %q", got, want)
	}
	if template.Go.Version != sdk.Go.Version {
		t.Fatalf("go %s in the template and %s in the SDK", template.Go.Version, sdk.Go.Version)
	}
	// A release, which an author's go command can fetch: a prerelease is one, a pseudo-version is not.
	i := slices.IndexFunc(template.Require, func(r *modfile.Require) bool {
		return r.Mod.Path == "github.com/omniviewdev/plugin-sdk"
	})
	if i < 0 || !isRelease(template.Require[i].Mod.Version) {
		t.Fatalf("the template requires %v", template.Require)
	}
}
