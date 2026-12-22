package contract_test

import (
	"io/fs"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// The snapshot of every surface of the table is embedded, and says whose it is.
func TestEveryEmbeddedSnapshotIsReadable(t *testing.T) {
	for _, surface := range contract.Surfaces() {
		snapshot, err := contract.EmbeddedSnapshot(surface.ID)
		require.NoError(t, err, surface.ID)
		require.Equal(t, surface.ID, snapshot.ID)
		require.Equal(t, surface.Native, snapshot.Native)
	}
}

// A detail item is not in the index, and its revision is still answered: from the one snapshot of its surface, which is
// read on demand.
func TestLookupAnswersDetailItemsFromTheSnapshot(t *testing.T) {
	const resource = "sdk/resource@5"
	snapshot, err := contract.EmbeddedSnapshot(resource)
	require.NoError(t, err)
	var detail contract.Item
	for _, item := range snapshot.Items {
		if contract.IsDetail(item.Key) && item.Since > 0 {
			detail = item
			break
		}
	}
	require.NotEmpty(t, detail.Key, "a detail item introduced after the first revision")

	index, err := contract.ParseIndex([]byte(contract.EmbeddedIndex()))
	require.NoError(t, err)
	for _, surface := range index.Surfaces {
		require.NotContains(t, surface.Items, detail, "the index keeps no detail")
	}

	item, found, err := contract.Lookup(resource, detail.Key)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, detail, item)

	since, found, err := contract.Since(resource, detail.Key)
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, detail.Since, since)
	require.Positive(t, since)

	// A structural item is answered the same way, and one that is not there is not found.
	since, found, err = contract.Since(resource, "trait:actionAccess")
	require.NoError(t, err)
	require.True(t, found)
	require.Zero(t, since)
	_, found, err = contract.Since(resource, detail.Key+"x")
	require.NoError(t, err)
	require.False(t, found)
}

func TestLookupRefusesWhatIsNotASurface(t *testing.T) {
	for _, id := range []string{"sdk/nothing@1", "", "../x", "sdk/resource@5/../../x", `sdk\resource@5`} {
		_, _, err := contract.Lookup(id, "trait:x")
		require.ErrorIs(t, err, contract.ErrNoSnapshot, id)
	}
}

// countingFS counts the bytes read from the files it opens, and has no ReadFile of its own.
type countingFS struct {
	files fstest.MapFS
	read  *int
}

func (c countingFS) Open(name string) (fs.File, error) {
	file, err := c.files.Open(name)
	if err != nil {
		return nil, err
	}
	return countingFile{File: file, read: c.read}, nil
}

type countingFile struct {
	fs.File
	read *int
}

func (f countingFile) Read(p []byte) (int, error) {
	n, err := f.File.Read(p)
	*f.read += n
	return n, err
}

// A snapshot is read through the limit of the format and the strict reader: a file of any size costs at most the limit,
// and a file with a member it does not know, or one twice, is refused.
func TestReadSnapshotIsBoundedAndStrict(t *testing.T) {
	const id = "sdk/capabilities@1"
	name := contract.SnapshotFile(id)

	var read int
	huge := countingFS{files: fstest.MapFS{name: {Data: make([]byte, 8*contract.MaxSnapshotBytes)}}, read: &read}
	_, err := contract.ReadSnapshot(huge, id)
	require.ErrorIs(t, err, contract.ErrIndexTooLarge)
	require.Zero(t, read, "refused by its size, before it is read")

	// A file that grew after its size was taken is read through the limit all the same.
	grown := leakyFS{MapFS: fstest.MapFS{name: {Data: []byte("{}")}}, read: &read, size: 2 * contract.MaxSnapshotBytes}
	_, err = contract.ReadSnapshot(grown, id)
	require.ErrorIs(t, err, contract.ErrIndexTooLarge)
	require.Positive(t, read)
	require.LessOrEqual(t, read, contract.MaxSnapshotBytes+1)

	valid := `{"id":"sdk/capabilities@1","native":"CapabilitiesMajor","revision":0,"kind":["enum"],` +
		`"direction":"produced","items":[{"key":"capability:a","since":0}]}`
	snapshot, err := contract.ReadSnapshot(fstest.MapFS{name: {Data: []byte(valid)}}, id)
	require.NoError(t, err)
	require.Equal(t, "capability:a", snapshot.Items[0].Key)

	_, err = contract.ReadSnapshot(fstest.MapFS{name: {Data: []byte(`{"id":"sdk/capabilities@1","ID":"x"}`)}}, id)
	require.Error(t, err)
	_, err = contract.ReadSnapshot(fstest.MapFS{name: {Data: []byte(valid)}}, "sdk/other@1")
	require.ErrorIs(t, err, contract.ErrNoSnapshot)
	other := `{"id":"sdk/other@1","native":"X","revision":0,"kind":[],"direction":"both","items":[]}`
	_, err = contract.ReadSnapshot(fstest.MapFS{name: {Data: []byte(other)}}, id)
	require.ErrorContains(t, err, "holds the snapshot of")
}
