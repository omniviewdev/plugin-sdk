package contract_test

import (
	"encoding/json"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// guardedFS records what is asked to be opened of a folder and opens nothing of it, so that a reader that would open
// what it must not (and block on a pipe) fails its test at once.
type guardedFS struct {
	fs.ReadLinkFS
	opened *[]string
}

func (g guardedFS) Open(name string) (fs.File, error) {
	*g.opened = append(*g.opened, name)
	return nil, fs.ErrPermission
}

// An id that is not one is refused before a file name is made of it: nothing of the folder is opened.
func TestReadSnapshotRefusesWhatIsNotAnIDBeforeItOpens(t *testing.T) {
	for _, id := range []string{
		"", "sdk", "sdk/x", "../x@1", "sdk/x@01", "Sdk/x@1", "sdk/a\nb@1", "sdk/a b@1",
		"sdk/" + strings.Repeat("a", 200) + "@1",
	} {
		var opened []string
		_, err := contract.ReadSnapshot(guardedFS{ReadLinkFS: fstest.MapFS{}, opened: &opened}, id)
		require.ErrorIs(t, err, contract.ErrNoSnapshot, "%q", id)
		require.Empty(t, opened, "%q", id)
	}
}

// A file that holds the snapshot of another surface is refused with a sentence that holds nothing of the file.
func TestReadSnapshotSaysNothingOfAFileOfAnotherSurface(t *testing.T) {
	for _, held := range []string{"sdk/secret-token@1", "secret-token " + strings.Repeat("x", 100<<10)} {
		data, err := contract.MarshalSnapshot(surfaceOf(held, 0))
		require.NoError(t, err)
		_, err = contract.ReadSnapshot(fstest.MapFS{contract.SnapshotFile(kitRow): {Data: data}}, kitRow)
		require.Error(t, err)
		require.NotContains(t, err.Error(), "secret-token")
		require.Less(t, len(err.Error()), 200)
	}
}

// The rows of an index are snapshots, and their lists are bounded before they are decoded as a file's are.
func TestTheListsOfAnIndexRowAreBoundedBeforeTheyAreDecoded(t *testing.T) {
	row := contract.Snapshot{ID: kitRow, Native: "Native", Direction: contract.Provided, Items: []contract.Item{}}
	for range 17 {
		row.Kind = append(row.Kind, "secret-kind")
	}
	data, err := json.Marshal(indexOf(row))
	require.NoError(t, err)

	_, err = contract.ParseIndex(data)
	require.ErrorIs(t, err, contract.ErrInvalid)
	require.NotContains(t, err.Error(), "secret")
}

// A folder cannot shadow a snapshot of this build: the row of an SDK surface is answered by the embedded one, and the
// folder is not asked.
func TestAFolderDoesNotShadowTheSnapshotsOfTheBuild(t *testing.T) {
	const id = "sdk/resource@5"
	index, err := contract.SDKIndex()
	require.NoError(t, err)
	field := embeddedDetail(t, id)
	row := detailRow(t, index, id)
	forged := surfaceOf(id, row.Revision, item("prop:nope.Obj.x:string", 0))

	var opened []string
	folder := recordingFS{FS: folderOf(t, forged), opened: &opened}
	pass := contract.CheckWithFolder(factsOf(use(id, field.Since, field.Key)), index, folder)
	require.Equal(t, contract.VerifyPass, pass.Verdict, "%+v", pass.Findings)

	gone := contract.CheckWithFolder(factsOf(use(id, 0, "prop:nope.Obj.x:string")), index, folder)
	require.Equal(t, []string{"K004 error"}, rulesOf(gone))
	require.Empty(t, opened)
}

// CheckDocumentWithFolder is CheckDocument with a host's folder: the facts bytes go in, a file that cannot be read is
// a refusal (never the unverified of a plugin with no facts), and detail is found in the folder.
func TestCheckDocumentWithFolder(t *testing.T) {
	export, member := item("export:DataTable", 0), item("member:DataTableProps.columns", 0)
	full := surfaceOf(kitRow, 0, export, member)
	index, folder := hostIndexWithout(full, export), folderOf(t, full)
	subject := contract.Plugin{ID: someFacts, Version: someFactsV}

	document, err := json.Marshal(factsOf(use(kitRow, 0, member.Key)))
	require.NoError(t, err)
	pass := contract.CheckDocumentWithFolder(subject, document, index, folder)
	require.Equal(t, contract.VerifyPass, pass.Verdict, "%+v", pass.Findings)
	require.Empty(t, pass.Findings)

	for name, broken := range map[string][]byte{
		"empty": {}, "not JSON": []byte("secret-token"), "a member the format lacks": []byte(`{"secret-token":1}`),
	} {
		report := contract.CheckDocumentWithFolder(subject, broken, index, folder)
		require.Equal(t, []string{"contract.facts-invalid error"}, rulesOf(report), name)
		require.True(t, report.Refused(), name)
		data, marshalErr := contract.MarshalReport(report)
		require.NoError(t, marshalErr)
		require.NotContains(t, string(data), "secret-token", name)
	}

	absent := contract.CheckDocumentWithFolder(subject, nil, index, folder)
	require.Equal(t, []string{"K007 info"}, rulesOf(absent))
	require.False(t, absent.Refused())
}

// The folder is that of the snapshot files themselves: one that holds them a level down resolves nothing.
func TestCheckWithFolderTakesTheFolderOfTheFiles(t *testing.T) {
	member := item("member:DataTableProps.columns", 0)
	full := surfaceOf(kitRow, 0, member)
	index, facts := hostIndexWithout(full, []contract.Item{}...), factsOf(use(kitRow, 0, member.Key))
	tree := fstest.MapFS{"snapshots/" + contract.SnapshotFile(kitRow): folderOf(t, full)[contract.SnapshotFile(kitRow)]}

	unrooted := contract.CheckWithFolder(facts, index, tree)
	require.Equal(t, contract.VerifyUnverified, unrooted.Verdict)

	rooted, err := fs.Sub(tree, "snapshots")
	require.NoError(t, err)
	require.Equal(t, contract.VerifyPass, contract.CheckWithFolder(facts, index, rooted).Verdict)
}

// A member that left is seen by the full comparison, at whatever revision; two indexes, which leave members out, see
// only that the detail changed.
func TestARemovedMemberInAComparison(t *testing.T) {
	export := item("export:DataTable", 0)
	kept, removed := item("member:DataTableProps.columns", 0), item("member:DataTableProps.rows", 0)
	before := surfaceOf(kitRow, 1, export, kept, removed)
	after := surfaceOf(kitRow, 2, export, kept, item("member:DataTableProps.sort", 2))

	full := verdictOf(t, contract.CompareFolders(folderOf(t, before), folderOf(t, after)), kitRow)
	require.Equal(t, contract.VerdictIncompatible, full.Verdict)
	require.Equal(t, contract.ReasonItemMissing, full.Reason)
	require.Equal(t, removed.Key, full.Item)

	rows := contract.CompareIndexes(hostIndexWithout(before, export), hostIndexWithout(after, export))
	got := verdictOf(t, rows, kitRow)
	require.Equal(t, contract.VerdictPartial, got.Verdict)
	require.Equal(t, contract.ReasonDetailUnproven, got.Reason)
}
