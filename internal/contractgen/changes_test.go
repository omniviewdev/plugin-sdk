package contractgen_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/contractgen"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// fixtureDir is the folder of the self-test fixtures of the change control, from the module root. Each fixture is a
// small module root: the snapshots that were committed (pkg/contract/snapshots), the items that the code provides now
// by the Native of each surface (current.json), the migration log (docs/plugins/MIGRATING.md), Go sources that the
// search for a shim reads (src), and what the check must say (expect.json).
const fixtureDir = "pkg/contract/testdata/changes"

type expectedFinding struct {
	Rule    string `json:"rule"`
	Surface string `json:"surface"`
	Item    string `json:"item"`
}

type expectation struct {
	Findings  []expectedFinding `json:"findings"`
	Revisions map[string]int    `json:"revisions"`
}

func readJSON(t *testing.T, fsys fs.FS, name string, into any) {
	t.Helper()
	data, err := fs.ReadFile(fsys, name)
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(data, into))
}

// runFixture generates from the fixture's current items against its committed snapshots and checks the change.
func runFixture(t *testing.T, name string) ([]contractgen.Finding, contractgen.Result) {
	t.Helper()
	fixture := os.DirFS(filepath.Join(moduleRoot(t), fixtureDir, name))
	var current map[string][]string
	readJSON(t, fixture, "current.json", &current)
	var sources []contractgen.Source
	for native, keys := range current {
		sources = append(sources, fixed(native, keys...))
	}
	result, err := contractgen.GenerateFrom(fixture, sources)
	require.NoError(t, err)
	baseline, err := contractgen.CommittedSnapshots(fixture)
	require.NoError(t, err)

	changes := contractgen.Changes{Baseline: baseline, Table: contract.Surfaces(), Fresh: result.Fresh}
	if log, readErr := fs.ReadFile(fixture, contractgen.MigrationLog); readErr == nil {
		changes.Log = log
	}
	if source, subErr := fs.Sub(fixture, "src"); subErr == nil {
		if _, statErr := fs.Stat(source, "."); statErr == nil {
			changes.Source = source
		}
	}
	return contractgen.CheckChanges(changes), result
}

// Each fixture says what the check must find, and what the generation does to the revision. A removed item with no bump
// fails; a bump that leaves a case on the old major, a name of the old major, or no entry in the migration log fails; a
// bump done right passes with the new major at revision 0; an added item passes and moves the revision.
func TestChangeFixtures(t *testing.T) {
	entries, err := os.ReadDir(filepath.Join(moduleRoot(t), fixtureDir))
	require.NoError(t, err)
	require.GreaterOrEqual(t, len(entries), 8, "the fixtures of the brief and the rules beside them")
	for _, entry := range entries {
		t.Run(entry.Name(), func(t *testing.T) {
			var want expectation
			readJSON(t, os.DirFS(filepath.Join(moduleRoot(t), fixtureDir, entry.Name())), "expect.json", &want)
			findings, result := runFixture(t, entry.Name())

			var got []expectedFinding
			for _, finding := range findings {
				got = append(got, expectedFinding{Rule: finding.Rule, Surface: finding.Surface, Item: finding.Item})
			}
			require.ElementsMatch(t, want.Findings, got)
			for id, revision := range want.Revisions {
				require.Equal(t, revision, snapshotNamed(t, result, id).Revision, id)
			}
		})
	}
}

// Findings name the surface and the rule, in a fixed order, and a finding that points into source names the file and
// the line.
func TestFindingsAreOrderedAndNameTheirPlace(t *testing.T) {
	findings, _ := runFixture(t, "bump-leftover-case")
	require.Len(t, findings, 1)
	require.Equal(t, "shim-case", findings[0].Rule)
	require.Contains(t, findings[0].Detail, "handler.go:")
	require.Contains(t, findings[0].String(), "sdk/exec-session@1")

	findings, _ = runFixture(t, "bump-leftover-name")
	require.Len(t, findings, 2)
	require.True(t, slices.IsSortedFunc(findings, func(a, b contractgen.Finding) int {
		return strings.Compare(a.String(), b.String())
	}))
	require.Contains(t, findings[0].Detail+findings[1].Detail, "DecodeV1")
	require.Contains(t, findings[0].Detail+findings[1].Detail, "sessionv1")
}

// A surface with two majors is refused, except the one named exception: sdk/logs keeps both until signals ends the
// first. A bump that leaves the old major in the table is the case the rule is for.
func TestOneMajorPerSurfaceExceptLogs(t *testing.T) {
	table := func(ids ...string) []contract.Surface {
		var out []contract.Surface
		for _, id := range ids {
			out = append(out, contract.Surface{ID: id, Native: "N" + id})
		}
		return out
	}
	findings := contractgen.CheckChanges(contractgen.Changes{Table: table("sdk/a@1", "sdk/a@2", "sdk/b@1")})
	require.Len(t, findings, 1)
	require.Equal(t, "two-majors", findings[0].Rule)
	require.Equal(t, "sdk/a@2", findings[0].Surface)

	require.Empty(t, contractgen.CheckChanges(contractgen.Changes{Table: table("sdk/logs@1", "sdk/logs@2")}))
	three := table("sdk/logs@1", "sdk/logs@2", "sdk/logs@3")
	require.NotEmpty(t, contractgen.CheckChanges(contractgen.Changes{Table: three}))

	var ours []string
	for _, surface := range contract.Surfaces() {
		ours = append(ours, surface.ID)
	}
	require.Empty(t, contractgen.CheckChanges(contractgen.Changes{Table: table(ours...)}), "the table of this build")
}

// A baseline surface whose id left the table with a new major in its place is a bump. When the new major is already in
// the baseline too, as logs v2 was, the old one ending is a bump too: it needs the entry in the log and no shim.
func TestEndingAMajorThatCoexistsIsABump(t *testing.T) {
	baseline := map[string]contract.Snapshot{
		"sdk/logs@1": {ID: "sdk/logs@1", Native: "LogsV1Major", Items: []contract.Item{{Key: "rpc:x"}}},
		"sdk/logs@2": {ID: "sdk/logs@2", Native: "LogsV2Major"},
	}
	table := []contract.Surface{{ID: "sdk/logs@2", Native: "LogsV2Major"}}
	findings := contractgen.CheckChanges(contractgen.Changes{Baseline: baseline, Table: table, Log: []byte("# log\n")})
	require.Len(t, findings, 1)
	require.Equal(t, "no-migration-entry", findings[0].Rule)
	require.Equal(t, "sdk/logs@1", findings[0].Surface)

	log := []byte("### `sdk/logs@1` → `sdk/logs@2`\n")
	require.Empty(t, contractgen.CheckChanges(contractgen.Changes{Baseline: baseline, Table: table, Log: log}))
	require.NotEmpty(t, contractgen.CheckChanges(contractgen.Changes{
		Baseline: baseline, Table: table, Log: []byte("### sdk/logs@1 → sdk/logs@2\n"),
	}), "the heading is the one the rule writes, with its code spans")
}

// fstestMap is a tree of files, by path.
func fstestMap(files map[string]string) fs.FS {
	tree := fstest.MapFS{}
	for name, content := range files {
		tree[name] = &fstest.MapFile{Data: []byte(content)}
	}
	return tree
}

// The shim search reads Go: a case on the old major is found whatever the spacing, in a switch that reads the surface's
// constant, and a case in a file that does not read it is another switch about another number.
func TestTheShimSearchReadsGo(t *testing.T) {
	baseline := map[string]contract.Snapshot{"sdk/exec-session@1": {ID: "sdk/exec-session@1", Native: "ExecSessionWire"}}
	table := []contract.Surface{{ID: "sdk/exec-session@2", Native: "ExecSessionWire"}}
	log := []byte("### `sdk/exec-session@1` → `sdk/exec-session@2`\n")
	check := func(files map[string]string) []contractgen.Finding {
		source := fstestMap(files)
		return contractgen.CheckChanges(contractgen.Changes{Baseline: baseline, Table: table, Log: log, Source: source})
	}
	reads := "package p\nimport \"c\"\nvar _ = c.ExecSessionWire\n"
	onOne := "func f(v int) { switch v { case 1: } }\n"

	require.Len(t, check(map[string]string{"a.go": reads + "func f(v int) { switch v { case 0, 1: } }\n"}), 1)
	require.Len(t, check(map[string]string{"a.go": reads + "func f(v string) { switch v { case \"1\": } }\n"}), 1,
		"a string major")
	require.Empty(t, check(map[string]string{"a.go": reads + "func f(v int) { switch v { case 2, 3: } }\n"}))
	require.Empty(t, check(map[string]string{"a.go": "package p\n" + onOne}), "a file that does not read the constant")
	require.Empty(t, check(map[string]string{"a_test.go": reads + onOne}), "tests are not code")
	require.Empty(t, check(map[string]string{"testdata/a.go": reads + onOne}), "testdata is not code")
	generated := "// Code generated by x. DO NOT EDIT.\n\n" + reads + onOne
	require.Empty(t, check(map[string]string{"a.pb.go": generated}))

	// A name that ends in V1 or v1, in a function, a method or a type, and not one that only holds the digits.
	declarations := []string{"func decodeV1() {}", "type wirev1 struct{}", "func (x T) ReadV1() {}", "type T struct{}"}
	for _, declaration := range declarations {
		got := check(map[string]string{"a.go": reads + declaration + "\n"})
		if strings.Contains(declaration, "1") {
			require.Len(t, got, 1, declaration)
			require.Equal(t, "shim-name", got[0].Rule)
		} else {
			require.Empty(t, got, declaration)
		}
	}
	require.Empty(t, check(map[string]string{"a.go": reads + "func decodeV11() {}\nvar v10 = 1\nfunc Revision1() {}\n"}))

	// A file that does not parse is a finding: a shim could be in it.
	broken := check(map[string]string{"a.go": "package p\nfunc ("})
	require.Len(t, broken, 1)
	require.Equal(t, "unreadable-source", broken[0].Rule)
}

// The code is what the committed snapshots say: for this tree, the real generation, against the committed snapshots and
// against the snapshots of a git ref when there is one (-against, as the baseline check reads it), finds no removed
// item, no removed surface and no unrecorded bump.
func TestContractChanges(t *testing.T) {
	root := os.DirFS(moduleRoot(t))
	result, err := contractgen.Generate(root)
	require.NoError(t, err)
	baseline, err := contractgen.CommittedSnapshots(root)
	require.NoError(t, err)
	if *against != "" {
		fromRef, refErr := contractgen.ReadBaseline(t.Context(), moduleRoot(t), *against)
		switch {
		case errors.Is(refErr, contractgen.ErrNoBaseline):
			if *againstRequired {
				require.FailNow(t, "the baseline is required", "%v", refErr)
			}
		default:
			require.NoError(t, refErr)
			for id, snapshot := range fromRef {
				baseline[id] = snapshot
			}
		}
	}
	log, err := fs.ReadFile(root, contractgen.MigrationLog)
	require.NoError(t, err)
	findings := contractgen.CheckChanges(contractgen.Changes{
		Baseline: baseline, Table: contract.Surfaces(), Fresh: result.Fresh, Source: root, Log: log,
	})
	var lines []string
	for _, finding := range findings {
		lines = append(lines, finding.String())
	}
	require.Empty(t, lines, "a break of a major that is not a new major")
}

// This build, compared with the snapshots of the baseline ref the way a consumer compares two builds, is compatible
// with it or ahead of it: never behind, never at odds, and never unreadable. It is skipped where the baseline is not.
func TestThisBuildIsNotBehindOrAtOddsWithTheBaseline(t *testing.T) {
	if *against == "" {
		t.Skip("-against is empty: no baseline to compare with")
	}
	fromRef, err := contractgen.ReadBaseline(t.Context(), moduleRoot(t), *against)
	if errors.Is(err, contractgen.ErrNoBaseline) {
		if *againstRequired {
			require.FailNow(t, "the baseline is required", "%v", err)
		}
		t.Skipf("no baseline to compare with (-against %s): %v", *against, err)
	}
	require.NoError(t, err)
	folder := fstest.MapFS{}
	for id, snapshot := range fromRef {
		data, marshalErr := contract.MarshalSnapshot(snapshot)
		require.NoError(t, marshalErr)
		folder[contract.SnapshotFile(id)] = &fstest.MapFile{Data: data}
	}
	report := contract.CompareFolders(contract.EmbeddedSnapshots(), folder)
	require.NoError(t, report.Err)
	for _, surface := range report.Surfaces {
		require.Contains(t, []contract.Verdict{contract.VerdictCompatible, contract.VerdictOlder}, surface.Verdict,
			"%s: %s %s", surface.ID, surface.Verdict, surface.Reason)
	}
}

// The check is sharp on the real tree: an item that the code stops providing is named, with its surface.
func TestContractChangesNameAnItemTheCodeStopsProviding(t *testing.T) {
	root := os.DirFS(moduleRoot(t))
	result, err := contractgen.Generate(root)
	require.NoError(t, err)
	baseline, err := contractgen.CommittedSnapshots(root)
	require.NoError(t, err)

	const id = "sdk/capabilities@1"
	dropped := result.Fresh[id][0]
	fresh := map[string][]string{}
	for key, value := range result.Fresh {
		fresh[key] = value
	}
	fresh[id] = result.Fresh[id][1:]
	findings := contractgen.CheckChanges(contractgen.Changes{Baseline: baseline, Table: contract.Surfaces(), Fresh: fresh})
	require.Len(t, findings, 1)
	require.Equal(t, contractgen.Finding{Rule: "missing-item", Surface: id, Item: dropped}, findings[0])
}
