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

// A bump goes up: a surface whose major is replaced by a lower one is not a bump, whatever the log says, and the
// baseline comparison skips both ids, so only this rule can see it. A successor that is only a number apart in text
// (@10 after @9) is greater.
func TestAMajorThatGoesDownIsNotABump(t *testing.T) {
	check := func(oldID, newID string, log string) []string {
		baseline := map[string]contract.Snapshot{oldID: {ID: oldID, Native: "N"}}
		table := []contract.Surface{{ID: newID, Native: "N"}}
		var out []string
		for _, finding := range contractgen.CheckChanges(contractgen.Changes{
			Baseline: baseline, Table: table, Log: []byte(log),
		}) {
			out = append(out, finding.Rule)
		}
		return out
	}
	heading := func(oldID, newID string) string { return "### `" + oldID + "` → `" + newID + "`\n" }

	require.Equal(t, []string{"major-not-greater"}, check("sdk/x@5", "sdk/x@4", heading("sdk/x@5", "sdk/x@4")),
		"a downgrade with a heading")
	require.Equal(t, []string{"major-not-greater"}, check("sdk/x@5", "sdk/x@4", ""), "and without one, once")
	require.Empty(t, check("sdk/x@5", "sdk/x@6", heading("sdk/x@5", "sdk/x@6")))
	require.Empty(t, check("sdk/x@9", "sdk/x@10", heading("sdk/x@9", "sdk/x@10")), "numbers, not text")
	require.Equal(t, []string{"major-not-greater"}, check("sdk/x@10", "sdk/x@9", heading("sdk/x@10", "sdk/x@9")))
}

// fstestMap is a tree of files, by path.
func fstestMap(files map[string]string) fs.FS {
	tree := fstest.MapFS{}
	for name, content := range files {
		tree[name] = &fstest.MapFile{Data: []byte(content)}
	}
	return tree
}

// A required JSON property added to an object that already exists breaks the producers that were built before it: they
// do not write it. It is a break of the major on a surface that a plugin produces (produced or both), and not on one
// that only the host supplies; a new object, an optional property, and a property that was optional are not.
func TestARequiredPropertyAddedToAnExistingObjectNeedsAMajor(t *testing.T) {
	const (
		name   = "prop:x.Obj.name:string"
		extra  = "prop:x.Obj.extra:string"
		maybe  = "prop:x.Obj.maybe:string:optional"
		fresh  = "prop:x.New.field:string"
		rpc    = "rpc:x.S.A:x.In->x.Out"
		before = "sdk/resource@5"
	)
	snapshot := func(direction string, keys ...string) contract.Snapshot {
		items := make([]contract.Item, len(keys))
		for i, key := range keys {
			items[i] = contract.Item{Key: key}
		}
		return contract.Snapshot{ID: before, Native: "ResourceWire", Direction: direction, Items: items}
	}
	check := func(direction string, now ...string) []string {
		table := []contract.Surface{{ID: before, Native: "ResourceWire", Direction: direction}}
		found := contractgen.CheckChanges(contractgen.Changes{
			Baseline: map[string]contract.Snapshot{before: snapshot(direction, rpc, name, maybe)},
			Table:    table,
			Fresh:    map[string][]string{before: now},
		})
		var out []string
		for _, finding := range found {
			out = append(out, finding.Rule+" "+finding.Item)
		}
		return out
	}
	same := []string{rpc, name, maybe}

	for _, direction := range []string{contract.Produced, contract.Both} {
		require.Equal(t, []string{"required-property-added " + extra}, check(direction, append(slices.Clone(same), extra)...),
			direction)
		require.Empty(t, check(direction, append(slices.Clone(same), fresh)...), "a property of a new object")
		require.Empty(t, check(direction, append(slices.Clone(same), "prop:x.Obj.more:string:optional")...), "optional")
	}
	require.Empty(t, check(contract.Provided, append(slices.Clone(same), extra)...), "the host supplies the object")
	// A property that was optional and is now required is the rule that names it, once.
	require.Equal(t, []string{"optional-made-required " + maybe},
		check(contract.Both, rpc, name, "prop:x.Obj.maybe:string"))
}

// A finding writes an item in quotes, with whatever a key could hold escaped, and bounded: no line break, no control
// character and no bidirectional mark reaches a log through it, however the baseline came by the key.
func TestAFindingEscapesAndBoundsTheItem(t *testing.T) {
	hostile := "capability:a\n\x1b[31m\u202e" + strings.Repeat("x", 1000)
	text := contractgen.Finding{Rule: "missing-item", Surface: "sdk/a@1", Item: hostile}.String()
	require.NotContains(t, text, "\n")
	require.NotContains(t, text, "\x1b")
	require.NotContains(t, text, "\u202e")
	require.LessOrEqual(t, len(text), 400)
	require.Contains(t, text, `"capability:a\n\x1b[31m\u202e`)

	plain := contractgen.Finding{Rule: "missing-item", Surface: "sdk/a@1", Item: "capability:log"}.String()
	require.Equal(t, `missing-item: sdk/a@1 "capability:log"`, plain)
}

// The snapshots that are compared with are read as a consumer reads another build's: one that fails the checks of the
// format is an error, and the error holds none of it, not a key that the change control would go on to print.
func TestCommittedSnapshotsAreCheckedAsTheyAreRead(t *testing.T) {
	file := func(snapshot contract.Snapshot) *fstest.MapFile {
		data, err := contract.MarshalSnapshot(snapshot)
		require.NoError(t, err)
		return &fstest.MapFile{Data: data}
	}
	snapshot := contract.Snapshot{
		ID: "sdk/a@1", Native: "N", Kind: []string{contract.KindProto}, Direction: contract.Both,
		Items: []contract.Item{{Key: "capability:a"}},
	}
	read := func(name string, s contract.Snapshot) error {
		_, err := contractgen.CommittedSnapshots(fstest.MapFS{contractgen.SnapshotDir + "/" + name: file(s)})
		return err
	}
	require.NoError(t, read("sdk__a@1.json", snapshot))

	hostile := snapshot
	hostile.Items = []contract.Item{{Key: "capability:secret-token-123\n\x1b[31m"}}
	err := read("sdk__a@1.json", hostile)
	require.ErrorIs(t, err, contract.ErrInvalid)
	require.NotContains(t, err.Error(), "secret-token-123")

	misnamed := snapshot
	misnamed.ID = "sdk/secret-token-123@1"
	err = read("sdk__a@1.json", misnamed)
	require.Error(t, err)
	require.NotContains(t, err.Error(), "secret-token-123")
}

// The shim search reads Go, in the packages that name the surface's constant: a case or a comparison on the old major
// is found in a switch or an expression on the constant or on a name set from it, wherever in the package; a name that
// ends in the old major is found in the package; and what is about another number, or in another package, is not.
func TestTheShimSearchReadsGo(t *testing.T) {
	baseline := map[string]contract.Snapshot{"sdk/exec-session@1": {ID: "sdk/exec-session@1", Native: "ExecSessionWire"}}
	table := []contract.Surface{{ID: "sdk/exec-session@2", Native: "ExecSessionWire"}}
	log := []byte("### `sdk/exec-session@1` → `sdk/exec-session@2`\n")
	check := func(files map[string]string) []contractgen.Finding {
		source := fstestMap(files)
		return contractgen.CheckChanges(contractgen.Changes{Baseline: baseline, Table: table, Log: log, Source: source})
	}
	reads := "package p\nimport \"c\"\nvar wire = c.ExecSessionWire\n"
	onOne := "func f() { switch wire { case 1: } }\n"
	other := "package p\nfunc f(v int) { switch v { case 1: } }\n"

	// A switch on the constant, on a name set from it (in the package, by any statement), or with the constant as one
	// of its cases; and a comparison.
	for name, body := range map[string]string{
		"a name set from the constant": "func f() { switch wire { case 0, 1: } }\n",
		"a string major":               "func f() { switch string(wire) { case \"1\": } }\n",
		"the constant":                 "func f() { switch c.ExecSessionWire { case 1: } }\n",
		"a case that is the constant":  "func f(v int) { switch v { case 1: case c.ExecSessionWire: } }\n",
		"a local copy of a name":       "func f() { w := wire; switch w { case 1: } }\n",
		"a field set from the constant": "type T struct{ wire int }\n" +
			"func f(t T) { t.wire = c.ExecSessionWire; switch t.wire { case 1: } }\n",
		"an equality":                          "func f() bool { return wire == 1 }\n",
		"an inequality with the sides swapped": "func f() bool { return 1 != wire }\n",
	} {
		require.Len(t, check(map[string]string{"a.go": reads + body}), 1, name)
	}
	require.Empty(t, check(map[string]string{"a.go": reads + "func f() { switch wire { case 2, 3: } }\n"}))
	require.Empty(t, check(map[string]string{"a.go": reads + "func f() bool { return wire == 10 }\n"}))

	// Blind spots, which the doc of the search states: a switch on a value that is not set from the constant.
	require.Empty(t, check(map[string]string{"a.go": reads + "func f(v int) { switch v { case 1: } }\n"}), "a parameter")

	// The package is searched, not the file: a switch in another file of it, and not one in another package.
	require.Len(t, check(map[string]string{"a.go": reads, "b.go": "package p\n" + onOne}), 1)
	require.Empty(t, check(map[string]string{"a.go": reads, "other/b.go": other}), "a package that does not name it")
	require.Empty(t, check(map[string]string{"a.go": "package p\n" + onOne}), "a package that does not name the constant")
	require.Empty(t, check(map[string]string{"a_test.go": reads + onOne}), "tests are not code")
	require.Empty(t, check(map[string]string{"testdata/a.go": reads + onOne}), "testdata is not code")
	require.Empty(t, check(map[string]string{"a.go": "package p\n// ExecSessionWire is a word here.\n" + onOne}),
		"a word in a comment is not the constant")
	generated := "// Code generated by x. DO NOT EDIT.\n\n" + reads + onOne
	require.Empty(t, check(map[string]string{"a.pb.go": generated}))

	// A name that ends in V1 or v1, in a function, a method or a type, and not one that only holds the digits; in a file
	// of the package that names the constant, and not in another package.
	declarations := []string{"func decodeV1() {}", "type wirev1 struct{}", "func (x T) ReadV1() {}", "type T struct{}"}
	for _, declaration := range declarations {
		got := check(map[string]string{"a.go": reads, "b.go": "package p\n" + declaration + "\n"})
		if strings.Contains(declaration, "1") {
			require.Len(t, got, 1, declaration)
			require.Equal(t, "shim-name", got[0].Rule)
		} else {
			require.Empty(t, got, declaration)
		}
	}
	require.Empty(t, check(map[string]string{"a.go": reads + "func decodeV11() {}\nvar v10 = 1\nfunc Revision1() {}\n"}))
	require.Empty(t, check(map[string]string{"a.go": reads, "other/b.go": "package p\nfunc decodeV1() {}\n"}))

	// A file of such a package that does not parse is a finding: a shim could be in it.
	broken := check(map[string]string{"a.go": reads, "b.go": "package p\nfunc ("})
	require.Len(t, broken, 1)
	require.Equal(t, "unreadable-source", broken[0].Rule)
	require.Equal(t, "b.go", broken[0].Detail)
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

// The real log has the entry of the `sdk/link@1` to `sdk/link@2` move under exactly the heading that the change control
// looks for: with the old major in a baseline, the check finds no missing entry, and it does when the log lacks it.
func TestTheLinkMajorMoveHasItsEntryInTheLog(t *testing.T) {
	root := os.DirFS(moduleRoot(t))
	result, err := contractgen.Generate(root)
	require.NoError(t, err)
	committed, err := contractgen.CommittedSnapshots(root)
	require.NoError(t, err)
	old, ok := committed["sdk/link@2"]
	require.True(t, ok)
	old.ID = "sdk/link@1"
	log, err := fs.ReadFile(root, contractgen.MigrationLog)
	require.NoError(t, err)

	missing := func(log []byte) bool {
		for _, finding := range contractgen.CheckChanges(contractgen.Changes{
			Baseline: map[string]contract.Snapshot{"sdk/link@1": old}, Table: contract.Surfaces(), Fresh: result.Fresh,
			Log: log,
		}) {
			if finding.Rule == "no-migration-entry" && finding.Surface == "sdk/link@1" {
				return true
			}
		}
		return false
	}
	require.False(t, missing(log), "the log has the heading of the move")
	require.True(t, missing(nil), "the check does ask for it")
}

// continuingProblems are the surfaces whose major both builds have and that are not compatible or older: this build
// is to be compatible with the baseline, or ahead of it, on every major that goes on. A major that only one of them has
// is a transition, which the change control checks (the heading in the log, no shim left), so it is not asked of here:
// it could never pass, and a bump would never be allowed. A surface that could not be named is a problem.
func continuingProblems(report contract.Report, this, baseline map[string]bool) []string {
	var problems []string
	for _, surface := range report.Surfaces {
		if surface.ID != "" && (!this[surface.ID] || !baseline[surface.ID]) {
			continue
		}
		if surface.Verdict != contract.VerdictCompatible && surface.Verdict != contract.VerdictOlder {
			problems = append(problems, surface.ID+": "+string(surface.Verdict)+" "+string(surface.Reason))
		}
	}
	return problems
}

// The baseline comparison asks nothing of a major that ends or begins, and everything of one that goes on.
func TestOnlyAMajorThatGoesOnIsHeldToTheBaseline(t *testing.T) {
	file := func(snapshot contract.Snapshot) *fstest.MapFile {
		data, err := contract.MarshalSnapshot(snapshot)
		require.NoError(t, err)
		return &fstest.MapFile{Data: data}
	}
	row := func(id string, revision int, items ...contract.Item) contract.Snapshot {
		return contract.Snapshot{
			ID: id, Native: "N", Revision: revision, Kind: []string{contract.KindProto}, Direction: contract.Both,
			Items: items,
		}
	}
	a, b := contract.Item{Key: "rpc:x.S.A:i->o"}, contract.Item{Key: "rpc:x.S.B:i->o", Since: 1}
	folder := func(snapshots ...contract.Snapshot) fstest.MapFS {
		out := fstest.MapFS{}
		for _, snapshot := range snapshots {
			out[contract.SnapshotFile(snapshot.ID)] = file(snapshot)
		}
		return out
	}
	problems := func(this, baseline fstest.MapFS) []string {
		report := contract.CompareFolders(this, baseline)
		require.NoError(t, report.Err)
		ids := func(folder fstest.MapFS) map[string]bool {
			out := map[string]bool{}
			for name := range folder {
				id, _ := strings.CutSuffix(strings.Replace(name, "__", "/", 1), ".json")
				out[id] = true
			}
			return out
		}
		return continuingProblems(report, ids(this), ids(baseline))
	}

	// sdk/logs@1 ends and sdk/logs@2 begins, beside a surface that goes on unchanged and one that goes on and grows.
	baseline := folder(row("sdk/logs@1", 1, a), row("sdk/x@1", 0, a), row("sdk/y@1", 0, a))
	this := folder(row("sdk/logs@2", 0, a), row("sdk/x@1", 0, a), row("sdk/y@1", 1, a, b))
	require.Empty(t, problems(this, baseline), "a bump, and an addition")

	// A major that goes on and has lost an item, or is behind, or cannot be read, is a problem.
	lost := folder(row("sdk/logs@2", 0, a), row("sdk/x@1", 1, a, b), row("sdk/y@1", 0, a))
	require.Len(t, problems(folder(row("sdk/logs@2", 0, a), row("sdk/x@1", 0, a), row("sdk/y@1", 0, a)),
		folder(row("sdk/x@1", 1, a, b), row("sdk/y@1", 0, a))), 1, "this is behind the baseline")
	require.NotEmpty(t, problems(lost, folder(row("sdk/x@1", 0, a, contract.Item{Key: "rpc:x.S.Z:i->o"}))), "an item left")
	broken := fstest.MapFS{contract.SnapshotFile("sdk/x@1"): {Data: []byte("{}")}}
	require.NotEmpty(t, problems(broken, folder(row("sdk/x@1", 0, a))), "unreadable")
}

// This build, compared with the snapshots of the baseline ref the way a consumer compares two builds, is compatible
// with it or ahead of it on every major that goes on: never behind, never at odds, and never unreadable. A major that
// ends or begins is the change control's. It is skipped where the baseline is not.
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
	this := map[string]bool{}
	for _, surface := range contract.Surfaces() {
		this[surface.ID] = true
	}
	baseline := map[string]bool{}
	for id := range fromRef {
		baseline[id] = true
	}
	require.Empty(t, continuingProblems(report, this, baseline))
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
