package contract

import (
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
)

// The snapshot file of every surface, as snapshots/ holds them. The index keeps the structure of each surface and
// leaves out the detail of a field, a value, a reservation, a property and a member; the snapshot holds every item, and
// Lookup reads the one it needs when it is asked.
//
//go:embed snapshots/*.json
var snapshotFiles embed.FS

// ErrNoSnapshot reports a surface that has no snapshot: an id that is not in the table, or not an id at all.
var ErrNoSnapshot = errors.New("contract: no snapshot of that surface")

// errOtherSurface reports a snapshot file that holds another surface's snapshot. It holds nothing of the file.
var errOtherSurface = errors.New("contract: a snapshot file holds the snapshot of another surface")

// ReadSnapshot reads the snapshot of a surface from a folder of snapshot files, such as the snapshots/ folder.
// The file is read through a limit of MaxSnapshotBytes, so a file of any size costs at most that much, and decoded by
// the strict reader of ParseSnapshot. An id that is not one is ErrNoSnapshot, and nothing is opened for it. A snapshot
// that holds another surface's id is an error. So is a file that is not a regular one, which is not opened where the
// folder can say what it is without opening it (os.DirFS, an os.Root and fstest.MapFS can), and a file whose size is
// above the limit, which is not read. A directory on disk that something else may write is to be given as RootedFolder.
func ReadSnapshot(folder fs.FS, id string) (Snapshot, error) {
	snapshot, _, err := readSnapshot(folder, id, MaxSnapshotBytes)
	return snapshot, err
}

// readSnapshot is ReadSnapshot with a limit on the bytes read, which it also returns.
func readSnapshot(folder fs.FS, id string, limit int) (Snapshot, int, error) {
	if !validID(id) { // Which also makes the file name the name of one file of the folder.
		return Snapshot{}, 0, ErrNoSnapshot
	}
	name := SnapshotFile(id)
	// Asked before the open: a link can lead out of the folder, and the open of a pipe waits for a writer.
	listed, err := fs.Lstat(folder, name)
	if errors.Is(err, fs.ErrNotExist) {
		return Snapshot{}, 0, ErrNoSnapshot
	}
	if err != nil {
		return Snapshot{}, 0, err
	}
	if !listed.Mode().IsRegular() {
		return Snapshot{}, 0, notRegular(name)
	}
	file, err := folder.Open(name)
	if err != nil {
		return Snapshot{}, 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Snapshot{}, 0, err
	}
	if !info.Mode().IsRegular() {
		return Snapshot{}, 0, notRegular(name)
	}
	if info.Size() > int64(limit) {
		return Snapshot{}, 0, ErrIndexTooLarge
	}
	// The limit holds for a file that grows after its size was taken.
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil { // A failed read may have handed over bytes, which are charged all the same.
		return Snapshot{}, len(data), err
	}
	if len(data) > limit {
		return Snapshot{}, len(data), ErrIndexTooLarge
	}
	snapshot, err := ParseSnapshot(data)
	if err != nil {
		return Snapshot{}, len(data), err
	}
	if snapshot.ID != id {
		return Snapshot{}, len(data), errOtherSurface
	}
	return snapshot, len(data), nil
}

// notRegular is the error for a file of a folder that is a link, a pipe, a directory or a device.
func notRegular(name string) error { return fmt.Errorf("contract: %s is not a regular file", name) }

// EmbeddedSnapshots is the folder of the snapshot files of this build, as ReadSnapshot and CompareFolders read one.
func EmbeddedSnapshots() fs.FS {
	folder, err := fs.Sub(snapshotFiles, "snapshots")
	if err != nil { // The folder is embedded, so its name is valid.
		panic("contract: the embedded snapshots folder is missing")
	}
	return folder
}

// EmbeddedSnapshot reads the snapshot of a surface of this build, which is the committed file.
func EmbeddedSnapshot(id string) (Snapshot, error) {
	if !slices.ContainsFunc(Surfaces(), func(surface Surface) bool { return surface.ID == id }) {
		return Snapshot{}, ErrNoSnapshot
	}
	return ReadSnapshot(EmbeddedSnapshots(), id)
}

// Lookup answers whether a surface of this build provides an item, from the embedded snapshot of that surface, and
// says the item with the revision that introduced it. It answers for detail items too, which the index does not hold.
func Lookup(id, key string) (Item, bool, error) {
	snapshot, err := EmbeddedSnapshot(id)
	if err != nil {
		return Item{}, false, err
	}
	for _, item := range snapshot.Items {
		if item.Key == key {
			return item, true, nil
		}
	}
	return Item{}, false, nil
}

// Since is the revision of a surface that introduced an item, and whether the surface provides it.
func Since(id, key string) (int, bool, error) {
	item, found, err := Lookup(id, key)
	return item.Since, found, err
}
