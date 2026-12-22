package contract_test

import (
	"encoding/json"
	"fmt"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

const kitRow = "host/kit@0"

// hostIndexWithout is a host's index of one surface whose row leaves the members out, as the host's generator writes
// it: the digest is that of every item, members included. It is built by hand, so that it does not depend on IsDetail.
func hostIndexWithout(full contract.Snapshot, structural ...contract.Item) contract.Index {
	row := full
	row.Items = structural
	index := indexOf(row)
	index.Build.Owner = "host"
	return index
}

func folderOf(t *testing.T, snapshots ...contract.Snapshot) fstest.MapFS {
	t.Helper()
	folder := fstest.MapFS{}
	for _, s := range snapshots {
		data, err := contract.MarshalSnapshot(s)
		require.NoError(t, err)
		folder[contract.SnapshotFile(s.ID)] = &fstest.MapFile{Data: data}
	}
	return folder
}

// A member of a type is detail: it is never passed from an index that leaves it out, only from the snapshot of the
// same revision and digest, and one that the snapshot lacks is K004.
func TestAMemberIsResolvedAgainstTheSnapshotOfTheRow(t *testing.T) {
	export, member := item("export:DataTable", 0), item("member:DataTableProps.columns", 1)
	full := surfaceOf(kitRow, 1, export, member)
	index := hostIndexWithout(full, export)
	facts := factsOf(use(kitRow, 1, export.Key, member.Key))

	pass := contract.CheckWithFolder(facts, index, folderOf(t, full))
	require.Equal(t, contract.VerifyPass, pass.Verdict, "%+v", pass.Findings)
	require.Empty(t, pass.Findings)

	for name, report := range map[string]contract.VerifyReport{
		"no folder":           contract.Check(facts, index),
		"an empty folder":     contract.CheckWithFolder(facts, index, fstest.MapFS{}),
		"at another revision": contract.CheckWithFolder(facts, index, folderOf(t, surfaceOf(kitRow, 2, export, member))),
		"of another digest":   contract.CheckWithFolder(facts, index, folderOf(t, surfaceOf(kitRow, 1, export))),
	} {
		require.Equal(t, contract.VerifyUnverified, report.Verdict, name)
		require.Equal(t, []string{"contract.detail-unverifiable info"}, rulesOf(report), name)
	}

	gone := contract.CheckWithFolder(factsOf(use(kitRow, 0, "member:DataTableProps.rows")), index, folderOf(t, full))
	require.Equal(t, []string{"K004 error"}, rulesOf(gone))
	require.Equal(t, "member:DataTableProps.rows", gone.Findings[0].Item)
}

// A host merges its own rows with the SDK's: the SDK's detail is read from the snapshots embedded here and the host's
// from its folder, which holds no SDK snapshot.
func TestCheckWithFolderResolvesAMergedIndex(t *testing.T) {
	sdk, err := contract.SDKIndex()
	require.NoError(t, err)
	export, member := item("export:DataTable", 0), item("member:DataTableProps.columns", 0)
	full := surfaceOf(kitRow, 0, export, member)
	index := hostIndexWithout(full, export)
	index.Surfaces = append(index.Surfaces, sdk.Surfaces...)
	field := embeddedDetail(t, "sdk/resource@5")
	facts := factsOf(use(kitRow, 0, member.Key), use("sdk/resource@5", field.Since, field.Key))

	report := contract.CheckWithFolder(facts, index, folderOf(t, full))
	require.Equal(t, contract.VerifyPass, report.Verdict, "%+v", report.Findings)
	require.Empty(t, report.Findings)
}

// largeSnapshot holds as many members as make its file at least size bytes long.
func largeSnapshot(t testing.TB, size int) (contract.Snapshot, []byte) {
	t.Helper()
	items := []contract.Item{}
	for written := 0; written < size; {
		next := item(fmt.Sprintf("member:Widget%06d.property", len(items)), 0)
		items = append(items, next)
		written += len(next.Key) + len(`{"key":"","since":0}`)
	}
	snapshot := surfaceOf(kitRow, 0, items...)
	data, err := contract.MarshalSnapshot(snapshot)
	require.NoError(t, err)
	require.Greater(t, len(data), size)
	require.Less(t, len(data), contract.MaxSnapshotBytes)
	return snapshot, data
}

// One snapshot may be larger than an index: every reader of a snapshot takes it.
func TestASnapshotMayBeLargerThanAnIndex(t *testing.T) {
	require.Equal(t, 1<<20, contract.MaxSnapshotBytes)
	require.Equal(t, 256<<10, contract.MaxIndexBytes)
	snapshot, data := largeSnapshot(t, 300<<10)
	folder := fstest.MapFS{contract.SnapshotFile(kitRow): {Data: data}}

	parsed, err := contract.ParseSnapshot(data)
	require.NoError(t, err)
	require.Equal(t, snapshot, parsed)

	read, err := contract.ReadSnapshot(folder, kitRow)
	require.NoError(t, err)
	require.Equal(t, snapshot, read)

	require.Equal(t, contract.VerdictCompatible, contract.CompareFolders(folder, folder).Verdict())

	index := hostIndexWithout(snapshot, []contract.Item{}...)
	report := contract.CheckWithFolder(factsOf(use(kitRow, 0, snapshot.Items[0].Key)), index, folder)
	require.Equal(t, contract.VerifyPass, report.Verdict, "%+v", report.Findings)
}

// A snapshot above its limit is refused for its size, before anything of it is decoded, and costs at most the limit.
func TestASnapshotAboveItsLimitIsNotDecoded(t *testing.T) {
	huge := make([]byte, contract.MaxSnapshotBytes+1)
	_, err := contract.ParseSnapshot(huge)
	require.ErrorIs(t, err, contract.ErrIndexTooLarge)

	var read int
	files := countingFS{files: fstest.MapFS{contract.SnapshotFile(kitRow): {Data: huge}}, read: &read}
	_, err = contract.ReadSnapshot(files, kitRow)
	require.ErrorIs(t, err, contract.ErrIndexTooLarge)
	require.LessOrEqual(t, read, contract.MaxSnapshotBytes+1)
}

// The lists of a snapshot are bounded by the read itself, so a longer one is refused before it is decoded into memory,
// with a message that holds nothing of the document.
func TestTheListsOfASnapshotAreBoundedBeforeTheyAreDecoded(t *testing.T) {
	document := func(kinds, items int) []byte {
		snapshot := contract.Snapshot{ID: kitRow, Native: "Native", Direction: contract.Provided}
		for range kinds {
			snapshot.Kind = append(snapshot.Kind, "secret-kind")
		}
		for i := range items {
			snapshot.Items = append(snapshot.Items, item(fmt.Sprintf("member:secret%06d", i), 0))
		}
		data, err := json.Marshal(snapshot)
		require.NoError(t, err)
		require.Less(t, len(data), contract.MaxSnapshotBytes)
		return data
	}
	atTheBounds, err := contract.ParseSnapshot(document(16, contract.MaxItems))
	require.NoError(t, err)
	require.Len(t, atTheBounds.Items, contract.MaxItems)

	for name, data := range map[string][]byte{
		"items": document(1, contract.MaxItems+1),
		"kinds": document(17, 1),
	} {
		_, refused := contract.ParseSnapshot(data)
		require.ErrorIs(t, refused, contract.ErrInvalid, name)
		require.NotContains(t, refused.Error(), "secret", name)
	}
}
