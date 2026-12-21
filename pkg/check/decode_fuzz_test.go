package check_test

import (
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
)

// DecodePack reads files that nothing trusts: whatever the bytes are, it must return a pack or an error, and never
// panic, and a refused file gives no part of a pack. The seeds run with every test run.
func FuzzDecodePack(f *testing.F) {
	for _, seed := range []string{
		basePack,
		"",
		"{",
		"- a",
		"a: &b c\nd: *b\n",
		"schema: omniview.checks/v1\nchecks:\n  - {id: a, bind: {b: ~}}\n",
		"schema: omniview.checks/v1\nchecks:\n  - {id: a, bind: {b: {metric: {signal: s}, detector: {name: d}}}}\n",
		basePack + "---\n" + basePack,
	} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		pack, err := check.DecodePack(data)
		if err != nil && (len(pack.Checks) != 0 || pack.Schema != "") {
			t.Fatal("a refused pack is not empty")
		}
	})
}
