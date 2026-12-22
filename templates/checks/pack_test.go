// Go does not inherit a dependency's replace line, so a plugin that evaluates checks adds the SDK's to its own go.mod,
// and checktest.Run refuses to run without it:
// replace cel.dev/cel-go => github.com/omniviewdev/cel-go v0.33.2-0.20261028172556-d7bb038d8c7b

package checks_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	"github.com/omniviewdev/plugin-sdk/pkg/check/checktest"
	"github.com/omniviewdev/plugin-sdk/pkg/check/eval"
)

// pack reads the pack of this template. The paths that it names, such as a fixture or a page, are under this
// directory.
func pack(t *testing.T) check.Pack {
	t.Helper()
	data, err := os.ReadFile("checks/example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := check.DecodePack(data)
	if err != nil {
		t.Fatal(err)
	}
	return decoded
}

// Every check is proven by its fixtures: this is all the test that a pack needs.
func TestChecks(t *testing.T) {
	checktest.Run(t, []check.Pack{pack(t)}, ".")
}

// The uses of a pack are what a host must offer to run it. A change here is a change in what the pack needs.
func TestTheUsesOfThePack(t *testing.T) {
	lib, issues := eval.Compile("example", pack(t))
	uses, left := eval.Uses(lib)
	if len(issues) != 0 || len(left) != 0 {
		t.Fatal(issues, left)
	}
	got, err := json.MarshalIndent(uses, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/uses.json")
	if err != nil || string(got)+"\n" != string(want) {
		t.Fatalf("%v\n%s", err, got)
	}
}

// A page that the pack names is there.
func TestThePagesOfThePackExist(t *testing.T) {
	for _, data := range pack(t).Checks {
		pages := []string{data.Docs}
		for _, fix := range data.Fixes {
			pages = append(pages, fix.Steps)
		}
		for _, page := range pages {
			if page == "" {
				continue
			}
			if _, err := os.Stat(page); err != nil {
				t.Errorf("%s: %v", data.ID, err)
			}
		}
	}
}
