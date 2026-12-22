// Package contractgen writes the contract index of the SDK and one snapshot file per surface.
//
// The table of pkg/contract says which surfaces exist. A source reads one surface's items from the code that states
// them (a list of names, a schema file), never from a list kept here. Generate joins the two with the snapshots that
// are already committed, so that an item keeps the revision that introduced it and a regeneration that adds items
// moves the revision of its surface by one.
//
// Everything is written by `go test ./internal/contractgen -update`. The same test fails when a committed file differs
// from a fresh generation, and when a committed item is no longer provided: an item leaves a surface only with a new
// major.
package contractgen

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

const (
	// SnapshotDir is the folder of the snapshot files, from the module root.
	SnapshotDir = "pkg/contract/snapshots"
	// IndexPath is the committed index, from the module root.
	IndexPath = "pkg/contract/index.json"
	// IndexRelease is the release that the committed index names: the tree, not a release. A release stamps its own.
	IndexRelease = "dev"
)

// itemKey is the pattern of schema/contract/index/v1.json for an item key.
var itemKey = regexp.MustCompile(`^[a-z][a-z0-9-]*:[^\s]+$`)

// Source reads the items of one surface from the code that states them.
type Source struct {
	// Native names the surface by its Native field in the table, which holds across a bump of its major.
	Native string
	// Items returns the keys of the items, in any order. root is the module root.
	Items func(root fs.FS) ([]string, error)
}

// Result is a generation: the snapshots, the index that holds them, the files to write and what is wrong.
type Result struct {
	// Snapshots are in table order.
	Snapshots []contract.Snapshot
	// Index holds the snapshots.
	Index contract.Index
	// Files holds the content of every generated file, by its path from the module root.
	Files map[string][]byte
	// Orphans are the committed snapshot files of a surface that is not in the table.
	Orphans []string
	// Missing holds, by surface id, the committed items that the code no longer provides.
	Missing map[string][]string
	// Fresh holds, by surface id, the keys the code provides now, sorted: what the sources read, before the merge
	// with the committed snapshot keeps an item that left.
	Fresh map[string][]string
}

// Generate reads the code with the sources of this module and the committed snapshots under root.
func Generate(root fs.FS) (Result, error) { return GenerateFrom(root, Sources()) }

// GenerateFrom is Generate with the sources named by the caller.
func GenerateFrom(root fs.FS, sources []Source) (Result, error) {
	surfaces := contract.Surfaces()
	if err := checkSources(surfaces, sources); err != nil {
		return Result{}, err
	}
	previous, err := readSnapshots(root)
	if err != nil {
		return Result{}, err
	}

	result := Result{Missing: map[string][]string{}, Files: map[string][]byte{}, Fresh: map[string][]string{}}
	inTable := map[string]bool{}
	for _, surface := range surfaces {
		inTable[surface.ID] = true
		fresh, itemsErr := freshItems(root, surface, sources)
		if itemsErr != nil {
			return Result{}, fmt.Errorf("%s: %w", surface.ID, itemsErr)
		}
		result.Fresh[surface.ID] = fresh
		snapshot, missing := merge(surface, fresh, previous[surface.ID])
		if len(missing) > 0 {
			result.Missing[surface.ID] = missing
		}
		data, marshalErr := contract.MarshalSnapshot(snapshot)
		if marshalErr != nil {
			return Result{}, marshalErr
		}
		result.Snapshots = append(result.Snapshots, snapshot)
		result.Files[path.Join(SnapshotDir, contract.SnapshotFile(surface.ID))] = data
	}
	for id := range previous {
		if !inTable[id] {
			result.Orphans = append(result.Orphans, path.Join(SnapshotDir, contract.SnapshotFile(id)))
		}
	}
	slices.Sort(result.Orphans)

	result.Index = contract.Index{
		Format:   contract.IndexFormat,
		Build:    contract.Build{Owner: contract.IndexOwnerSDK, Version: IndexRelease},
		Surfaces: indexed(result.Snapshots),
	}
	index, err := contract.MarshalIndex(result.Index)
	if err != nil {
		return Result{}, err
	}
	result.Files[IndexPath] = index
	return result, nil
}

// indexed is the snapshots as the index holds them: without the items that contract.IsDetail names.
func indexed(snapshots []contract.Snapshot) []contract.Snapshot {
	out := make([]contract.Snapshot, len(snapshots))
	for i, snapshot := range snapshots {
		snapshot.Items = slices.DeleteFunc(slices.Clone(snapshot.Items), func(item contract.Item) bool {
			return contract.IsDetail(item.Key)
		})
		out[i] = snapshot
	}
	return out
}

// checkSources refuses a source that names no surface of the table. A surface may have several sources: its items are
// the union of what they read.
func checkSources(surfaces []contract.Surface, sources []Source) error {
	known := map[string]bool{}
	for _, surface := range surfaces {
		known[surface.Native] = true
	}
	for _, source := range sources {
		if !known[source.Native] {
			return fmt.Errorf("a source names %q, which is not the Native of a surface of the table", source.Native)
		}
	}
	return nil
}

// freshItems is the sorted, unique keys that the sources of a surface read now.
func freshItems(root fs.FS, surface contract.Surface, sources []Source) ([]string, error) {
	var keys []string
	for _, source := range sources {
		if source.Native != surface.Native {
			continue
		}
		items, err := source.Items(root)
		if err != nil {
			return nil, err
		}
		keys = append(keys, items...)
	}
	slices.Sort(keys)
	keys = slices.Compact(keys)
	for _, key := range keys {
		if !itemKey.MatchString(key) {
			return nil, fmt.Errorf("the item key %q is not a kind prefix and a name", key)
		}
	}
	return keys, nil
}

// merge joins the table row and the fresh keys with the committed snapshot of the same id. It never drops a committed
// item: that is a change of major, and the keys it would drop are returned as missing. A new item takes the revision
// after the committed one, and the revision moves once however many items are new.
func merge(surface contract.Surface, fresh []string, previous *contract.Snapshot) (contract.Snapshot, []string) {
	snapshot := contract.Snapshot{
		ID: surface.ID, Native: surface.Native, Kind: slices.Clone(surface.Kind), Direction: surface.Direction,
		Items: []contract.Item{},
	}
	if previous == nil {
		for _, key := range fresh {
			snapshot.Items = append(snapshot.Items, contract.Item{Key: key})
		}
		snapshot.Digest = contract.ItemsDigest(snapshot.Items)
		return snapshot, nil
	}

	since := map[string]int{}
	for _, item := range previous.Items {
		since[item.Key] = item.Since
	}
	snapshot.Revision = previous.Revision
	if slices.ContainsFunc(fresh, func(key string) bool { _, known := since[key]; return !known }) {
		snapshot.Revision++
	}
	var missing []string
	for key, introduced := range since {
		snapshot.Items = append(snapshot.Items, contract.Item{Key: key, Since: introduced})
		if !slices.Contains(fresh, key) {
			missing = append(missing, key)
		}
	}
	for _, key := range fresh {
		if _, known := since[key]; !known {
			snapshot.Items = append(snapshot.Items, contract.Item{Key: key, Since: snapshot.Revision})
		}
	}
	slices.SortFunc(snapshot.Items, func(a, b contract.Item) int { return strings.Compare(a.Key, b.Key) })
	snapshot.Digest = contract.ItemsDigest(snapshot.Items)
	slices.Sort(missing)
	return snapshot, missing
}

// readLimited reads a snapshot file through its limit, so a file of any size costs at most that much: one byte above
// the limit is enough to know that the file is too large.
func readLimited(root fs.FS, name string) ([]byte, error) {
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, contract.MaxSnapshotBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > contract.MaxSnapshotBytes {
		return nil, contract.ErrIndexTooLarge
	}
	return data, nil
}

// CommittedSnapshots reads the snapshot files under root, by surface id, and checks each as ValidateSnapshot does. A
// folder that does not exist holds none.
func CommittedSnapshots(root fs.FS) (map[string]contract.Snapshot, error) {
	read, err := readSnapshots(root)
	if err != nil {
		return nil, err
	}
	out := make(map[string]contract.Snapshot, len(read))
	for id, snapshot := range read {
		if checkErr := checkCompared(contract.SnapshotFile(id), *snapshot); checkErr != nil {
			return nil, checkErr
		}
		out[id] = *snapshot
	}
	return out, nil
}

// readSnapshots reads the committed snapshot files by surface id. A folder that does not exist holds none.
func readSnapshots(root fs.FS) (map[string]*contract.Snapshot, error) {
	entries, err := fs.ReadDir(root, SnapshotDir)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]*contract.Snapshot{}, nil
	}
	if err != nil {
		return nil, err
	}
	snapshots := map[string]*contract.Snapshot{}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			return nil, fmt.Errorf("%s holds %q, which is not a snapshot file", SnapshotDir, entry.Name())
		}
		data, readErr := readLimited(root, path.Join(SnapshotDir, entry.Name()))
		if readErr != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name(), readErr)
		}
		snapshot, parseErr := contract.ParseSnapshot(data)
		if parseErr != nil {
			return nil, fmt.Errorf("%s: %w", entry.Name(), parseErr)
		}
		if contract.SnapshotFile(snapshot.ID) != entry.Name() {
			return nil, fmt.Errorf("%s holds the snapshot of another surface", entry.Name())
		}
		snapshots[snapshot.ID] = &snapshot
	}
	return snapshots, nil
}
