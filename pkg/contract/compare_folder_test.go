package contract_test

import (
	"errors"
	"io/fs"
	"strconv"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// trickleFS lists a folder a few entries at a time, as a file system may: each ReadDir returns fewer entries than were
// asked for, and io.EOF only at the end.
type trickleFS struct {
	fs.FS
	per int
}

type trickleDir struct {
	fs.ReadDirFile
	per int
}

func (f trickleFS) Open(name string) (fs.File, error) {
	file, err := f.FS.Open(name)
	if err != nil {
		return nil, err
	}
	if dir, ok := file.(fs.ReadDirFile); ok && name == "." {
		return trickleDir{ReadDirFile: dir, per: f.per}, nil
	}
	return file, nil
}

func (d trickleDir) ReadDir(n int) ([]fs.DirEntry, error) {
	if n <= 0 || n > d.per {
		n = d.per
	}
	return d.ReadDirFile.ReadDir(n)
}

// recordingFS notes each file that is opened.
type recordingFS struct {
	fs.FS
	opened *[]string
}

func (f recordingFS) Open(name string) (fs.File, error) {
	*f.opened = append(*f.opened, name)
	return f.FS.Open(name)
}

func snapshotFiles(t *testing.T, count int) fstest.MapFS {
	t.Helper()
	folder := fstest.MapFS{}
	for i := range count {
		snapshot := surfaceOf("sdk/s"+strconv.Itoa(i)+"@1", 0)
		data, err := contract.MarshalSnapshot(snapshot)
		require.NoError(t, err)
		folder[contract.SnapshotFile(snapshot.ID)] = &fstest.MapFile{Data: data}
	}
	return folder
}

// A listing that comes back a few entries at a time is read to its end: a folder is not compared by its first three
// files. One that runs past the bound is an error however it is delivered.
func TestAFolderIsListedToTheEnd(t *testing.T) {
	folder := trickleFS{FS: snapshotFiles(t, 10), per: 3}
	report := contract.CompareFolders(folder, folder)
	require.NoError(t, report.Err)
	require.Len(t, report.Surfaces, 10)
	require.Equal(t, contract.VerdictCompatible, report.Verdict())

	many := trickleFS{FS: snapshotFiles(t, contract.MaxSurfaces+3), per: 7}
	require.Error(t, contract.CompareFolders(many, folder).Err)
	exact := trickleFS{FS: snapshotFiles(t, contract.MaxSurfaces), per: 7}
	require.NoError(t, contract.CompareFolders(exact, exact).Err)
}

// What a folder holds, all together, is bounded: the sizes that the listing gives are added before a file is opened,
// so a folder of files that are each under the limit costs nothing past the listing.
func TestAFolderIsBoundedInAllItsFiles(t *testing.T) {
	pad := func(size int) *fstest.MapFile {
		data := make([]byte, size)
		copy(data, "{}")
		for i := 2; i < size; i++ {
			data[i] = ' '
		}
		return &fstest.MapFile{Data: data}
	}
	big := fstest.MapFS{}
	for i := range 20 {
		big[contract.SnapshotFile("sdk/s"+strconv.Itoa(i)+"@1")] = pad(contract.MaxIndexBytes - 1)
	}
	var read int
	var opened []string
	listing := recordingFS{FS: countingFS{files: big, read: &read}, opened: &opened}
	report := contract.CompareFolders(listing, snapshotFiles(t, 1))
	require.Error(t, report.Err)
	require.Equal(t, contract.VerdictUnreadable, report.Verdict())
	require.Zero(t, read)
	require.Equal(t, []string{"."}, opened, "the listing only")

	// The same count of files that together fit is read.
	fits := fstest.MapFS{}
	for i := range 4 {
		fits[contract.SnapshotFile("sdk/s"+strconv.Itoa(i)+"@1")] = pad(contract.MaxIndexBytes - 1)
	}
	require.NoError(t, contract.CompareFolders(fits, fits).Err)
	require.Less(t, 4*(contract.MaxIndexBytes-1), contract.MaxFolderBytes)
	require.LessOrEqual(t, contract.MaxFolderBytes, 4<<20, "the committed snapshots are about half a MiB")
}

// leakyFS lists files that say they are small and hand over size bytes before they fail, as a file system that is
// failing may (a read returns bytes together with an error), or as a file that grew does.
type leakyFS struct {
	fstest.MapFS
	read *int
	size int
}

type leakyFile struct {
	fs.File
	left int
	read *int
}

func (f leakyFS) Open(name string) (fs.File, error) {
	file, err := f.MapFS.Open(name)
	if err != nil || name == "." {
		return file, err
	}
	return &leakyFile{File: file, left: f.size, read: f.read}, nil
}

func (f *leakyFile) Read(p []byte) (int, error) {
	if f.left <= 0 {
		return 0, errors.New("the disk failed")
	}
	n := min(len(p), f.left)
	for i := range p[:n] {
		p[i] = ' '
	}
	*f.read += n
	f.left -= n
	return n, nil
}

// A read that fails after some bytes is charged for them: a folder of files that each fail late cannot be read past
// the bound of the folder.
func TestABudgetIsChargedForABrokenRead(t *testing.T) {
	var read int
	files := fstest.MapFS{}
	for i := range 40 {
		files[contract.SnapshotFile("sdk/s"+strconv.Itoa(i)+"@1")] = &fstest.MapFile{Data: []byte("{}")}
	}
	leaky := leakyFS{MapFS: files, read: &read, size: contract.MaxIndexBytes - 1}
	report := contract.CompareFolders(leaky, fstest.MapFS{})
	require.NoError(t, report.Err)
	require.Equal(t, contract.VerdictUnreadable, report.Verdict())
	require.LessOrEqual(t, read, contract.MaxFolderBytes+1)
	require.Greater(t, read, contract.MaxFolderBytes/2, "the files were read, up to the bound")
}

// An entry that is not a regular file is not opened: a link can lead out of the folder and a pipe can block the read.
func TestAFolderOpensRegularFilesOnly(t *testing.T) {
	good := snapshotFiles(t, 1)
	data := good[contract.SnapshotFile("sdk/s0@1")].Data
	for name, mode := range map[string]fs.FileMode{
		"a link":   fs.ModeSymlink,
		"a pipe":   fs.ModeNamedPipe,
		"a socket": fs.ModeSocket,
		"a device": fs.ModeDevice,
	} {
		t.Run(name, func(t *testing.T) {
			folder := fstest.MapFS{contract.SnapshotFile("sdk/s0@1"): {Data: data, Mode: mode}}
			var opened []string
			report := contract.CompareFolders(recordingFS{FS: folder, opened: &opened}, good)
			require.Equal(t, contract.VerdictUnreadable, report.Verdict())
			require.Equal(t, contract.VerdictUnreadable, verdictOf(t, report, "sdk/s0@1").Verdict)
			require.NotContains(t, opened, contract.SnapshotFile("sdk/s0@1"))
		})
	}
}
