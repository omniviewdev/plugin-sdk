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
// leaves out the detail of a field, a value, a reservation and a property; the snapshot holds every item, and Lookup
// reads the one it needs when it is asked.
//
//go:embed snapshots/*.json
var snapshotFiles embed.FS

// ErrNoSnapshot reports a surface that has no snapshot: an id that is not in the table, or not an id at all.
var ErrNoSnapshot = errors.New("contract: no snapshot of that surface")

// ReadSnapshot reads the snapshot of a surface from a folder of snapshot files, such as the snapshots/ folder.
// The file is read through a limit of MaxSnapshotBytes, so a file of any size costs at most that much, and decoded by
// the strict reader of ParseSnapshot. A snapshot that holds another surface's id is an error, and so is a file that is
// not a regular one.
func ReadSnapshot(folder fs.FS, id string) (Snapshot, error) {
	snapshot, _, err := readSnapshot(folder, id, MaxSnapshotBytes)
	return snapshot, err
}

// readSnapshot is ReadSnapshot with a limit on the bytes read, which it also returns.
func readSnapshot(folder fs.FS, id string, limit int) (Snapshot, int, error) {
	name := SnapshotFile(id)
	if !fs.ValidPath(name) || name != SnapshotFile(id) || len(id) == 0 {
		return Snapshot{}, 0, ErrNoSnapshot
	}
	file, err := folder.Open(name)
	if errors.Is(err, fs.ErrNotExist) {
		return Snapshot{}, 0, ErrNoSnapshot
	}
	if err != nil {
		return Snapshot{}, 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return Snapshot{}, 0, err
	}
	if !info.Mode().IsRegular() {
		return Snapshot{}, 0, fmt.Errorf("contract: %s is not a regular file", name)
	}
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
		return Snapshot{}, len(data), fmt.Errorf("contract: %s holds the snapshot of %s", name, snapshot.ID)
	}
	return snapshot, len(data), nil
}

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
