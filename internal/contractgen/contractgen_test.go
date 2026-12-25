package contractgen_test

import (
	"flag"
	"io/fs"
	"math/rand/v2"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/contractgen"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

//nolint:gochecknoglobals // A test flag.
var update = flag.Bool("update", false, "rewrite the contract index and the snapshots from the table and the code")

const filePermissions = 0o644

// moduleRoot is the directory of go.mod, found from the test's directory.
func moduleRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	require.NoError(t, err)
	for {
		if _, err = os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		require.NotEqual(t, dir, parent, "no go.mod above the test directory")
		dir = parent
	}
}

// TestCommittedFilesAreAFreshGeneration is the drift test. With -update it writes every generated file and removes the
// snapshot of a surface that left the table; without it, a committed file that differs from a fresh generation, a file
// that is missing, and a snapshot with no surface all fail.
func TestCommittedFilesAreAFreshGeneration(t *testing.T) {
	root := moduleRoot(t)
	result, err := contractgen.Generate(os.DirFS(root))
	require.NoError(t, err)

	if *update {
		for name, data := range result.Files {
			require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o750))
			require.NoError(t, os.WriteFile(filepath.Join(root, name), data, filePermissions))
		}
		for _, orphan := range result.Orphans {
			require.NoError(t, os.Remove(filepath.Join(root, orphan)))
		}
		result.Orphans = nil
	}

	const advice = "run `go test ./internal/contractgen -update` and commit the files"
	for name, want := range result.Files {
		got, readErr := os.ReadFile(filepath.Join(root, name))
		require.NoError(t, readErr, "%s is missing: %s", name, advice)
		require.Equal(t, string(want), string(got), "%s differs from a fresh generation: %s", name, advice)
	}
	require.Empty(t, result.Orphans, "a snapshot of a surface that is not in the table: %s", advice)
	require.Empty(t, result.Missing,
		"a committed item is no longer provided; an item leaves a surface only with a new major")
}

// withPrefix is the keys that start with prefix.
func withPrefix(keys []string, prefix string) []string {
	return slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return !strings.HasPrefix(key, prefix) })
}

// The index is the snapshots without their detail: the same surfaces, revisions and items, minus the items that
// contract.IsDetail names, and the snapshots keep all of them.
func TestIndexIsTheSnapshotsWithoutDetail(t *testing.T) {
	result, err := contractgen.Generate(os.DirFS(moduleRoot(t)))
	require.NoError(t, err)
	require.Len(t, result.Index.Surfaces, len(result.Snapshots))
	var detail int
	for i, snapshot := range result.Snapshots {
		indexed := result.Index.Surfaces[i]
		require.Equal(t, snapshot.ID, indexed.ID)
		require.Equal(t, snapshot.Revision, indexed.Revision)
		want := []contract.Item{}
		for _, item := range snapshot.Items {
			if contract.IsDetail(item.Key) {
				detail++
			} else {
				want = append(want, item)
			}
		}
		require.Equal(t, want, indexed.Items, snapshot.ID)
	}
	require.Positive(t, detail, "the snapshots hold the detail")
	data, err := contract.MarshalIndex(result.Index)
	require.NoError(t, err)
	require.Less(t, len(data), contract.MaxIndexBytes)
}

func TestEverySurfaceOfTheTableHasASnapshot(t *testing.T) {
	result, err := contractgen.Generate(os.DirFS(moduleRoot(t)))
	require.NoError(t, err)
	var ids []string
	for _, surface := range contract.Surfaces() {
		ids = append(ids, surface.ID)
	}
	var got []string
	for _, snapshot := range result.Snapshots {
		got = append(got, snapshot.ID)
	}
	require.Equal(t, ids, got)
	for _, id := range ids {
		require.Contains(t, result.Files, path.Join(contractgen.SnapshotDir, contract.SnapshotFile(id)))
	}
}

// What the generators read is the code. The capability list, the trait lists and the schema are read here from their
// own packages and files, and the snapshots hold exactly them.
func TestSnapshotsHoldWhatTheCodeStates(t *testing.T) {
	root := os.DirFS(moduleRoot(t))
	result, err := contractgen.Generate(root)
	require.NoError(t, err)
	byNative := map[string]contract.Snapshot{}
	for _, snapshot := range result.Snapshots {
		byNative[snapshot.Native] = snapshot
	}
	keys := func(snapshot contract.Snapshot) []string {
		var out []string
		for _, item := range snapshot.Items {
			out = append(out, item.Key)
		}
		return out
	}

	var capabilities []string
	for _, name := range capability.Names() {
		capabilities = append(capabilities, "capability:"+name)
	}
	slices.Sort(capabilities)
	require.Equal(t, capabilities, keys(byNative["CapabilitiesMajor"]))

	resource := keys(byNative["ResourceWire"])
	require.Contains(t, resource, "trait:connectionReadiness")
	require.Contains(t, resource, "trait:mutationPatch")
	require.NotContains(t, resource, "trait:bestEffortUpdates", "the legacy name grants nothing")
	require.Len(t, withPrefix(resource, "trait:"), 38)

	credential := keys(byNative["CredentialWire"])
	require.Contains(t, credential, "trait:credential.material.v1")
	require.Len(t, withPrefix(credential, "trait:"), 13)

	manifest := keys(byNative["ManifestMajor"])
	for _, key := range []string{
		"key:id", "key:capabilities", "key:requires.connections", "key:requires.connections[].plugin",
		"key:maintainers[].email", "key:state_isolation.schema_version", "key:telemetry.ui.events[].attributes[].key",
	} {
		require.Contains(t, manifest, key)
	}
	for _, retired := range []string{"key:components", "key:dependencies", "key:theme", "key:schema_version"} {
		require.NotContains(t, manifest, retired, "a retired key is not part of the contract")
	}

	// A surface that no generator reads yet has no items, and a constant surface never has any.
	require.Empty(t, byNative["HandshakeProtocol"].Items)
	require.Empty(t, byNative["RPCMetaProtocol"].Items)
	require.Empty(t, byNative["CatalogAdmissionFrame"].Items)
}

// Item keys are a kind prefix and a name, sorted, and no key is twice in a snapshot.
func TestItemsAreSortedUniqueAndWellFormed(t *testing.T) {
	result, err := contractgen.Generate(os.DirFS(moduleRoot(t)))
	require.NoError(t, err)
	pattern := regexp.MustCompile(`^[a-z][a-z0-9-]*:[^\s]+$`)
	for _, snapshot := range result.Snapshots {
		var keys []string
		for _, item := range snapshot.Items {
			require.Regexp(t, pattern, item.Key, snapshot.ID)
			require.LessOrEqual(t, item.Since, snapshot.Revision, snapshot.ID)
			keys = append(keys, item.Key)
		}
		require.True(t, slices.IsSorted(keys), snapshot.ID)
		require.Len(t, slices.Compact(slices.Clone(keys)), len(keys), snapshot.ID)
	}
}

// Two generations are the same bytes, whatever order the sources and their items come in, and nothing in a file
// depends on the machine: no absolute path, no time.
func TestGenerationIsDeterministic(t *testing.T) {
	root := os.DirFS(moduleRoot(t))
	first, err := contractgen.Generate(root)
	require.NoError(t, err)
	second, err := contractgen.Generate(root)
	require.NoError(t, err)
	require.Equal(t, first.Files, second.Files)

	for seed := range uint64(5) {
		shuffler := rand.New(rand.NewPCG(seed, seed+1))
		sources := contractgen.Sources()
		for i := range sources {
			read := sources[i].Items
			sources[i].Items = func(r fs.FS) ([]string, error) {
				items, readErr := read(r)
				shuffler.Shuffle(len(items), func(a, b int) { items[a], items[b] = items[b], items[a] })
				return append(items, items...), readErr // a source may repeat a key
			}
		}
		shuffler.Shuffle(len(sources), func(a, b int) { sources[a], sources[b] = sources[b], sources[a] })
		shuffled, genErr := contractgen.GenerateFrom(root, sources)
		require.NoError(t, genErr)
		require.Equal(t, first.Files, shuffled.Files, "seed %d", seed)
	}

	for name, data := range first.Files {
		require.NotContains(t, string(data), "\\\\", name)
		require.NotContains(t, string(data), moduleRoot(t), name)
		require.True(t, strings.HasSuffix(string(data), "}\n"), name)
	}
}

// fixed is a source that reads one list.
func fixed(native string, keys ...string) contractgen.Source {
	return contractgen.Source{Native: native, Items: func(fs.FS) ([]string, error) { return slices.Clone(keys), nil }}
}

func snapshotFile(t *testing.T, id string, revision int, items ...contract.Item) fstest.MapFile {
	t.Helper()
	surface := surfaceOf(t, id)
	data, err := contract.MarshalSnapshot(contract.Snapshot{
		ID: id, Native: surface.Native, Revision: revision, Kind: surface.Kind, Direction: surface.Direction, Items: items,
	})
	require.NoError(t, err)
	return fstest.MapFile{Data: data}
}

func surfaceOf(t *testing.T, id string) contract.Surface {
	t.Helper()
	for _, surface := range contract.Surfaces() {
		if surface.ID == id {
			return surface
		}
	}
	require.FailNow(t, "no surface "+id)
	return contract.Surface{}
}

// capabilitiesSnapshot is the snapshot of the capability list, the surface that these tests drive with fixed sources.
func capabilitiesSnapshot(t *testing.T, result contractgen.Result) contract.Snapshot {
	t.Helper()
	const id = "sdk/capabilities@1"
	for _, snapshot := range result.Snapshots {
		if snapshot.ID == id {
			return snapshot
		}
	}
	require.FailNow(t, "no snapshot "+id)
	return contract.Snapshot{}
}

// The first snapshot of a surface is revision 0 and every item is since 0.
func TestAFirstSnapshotStartsAtRevisionZero(t *testing.T) {
	result, err := contractgen.GenerateFrom(fstest.MapFS{},
		[]contractgen.Source{fixed("CapabilitiesMajor", "capability:b", "capability:a")})
	require.NoError(t, err)
	items := []contract.Item{{Key: "capability:a"}, {Key: "capability:b"}}
	require.Equal(t, contract.Snapshot{
		ID: "sdk/capabilities@1", Native: "CapabilitiesMajor", Revision: 0, Kind: []string{contract.KindEnum},
		Direction: contract.Produced, Digest: contract.ItemsDigest(items), Items: items,
	}, capabilitiesSnapshot(t, result))
}

// Every snapshot carries the digest of its own items, and its row of the index carries the same digest although the
// index holds only the structure: that is what lets two indexes tell that the detail of a surface moved.
func TestEverySnapshotCarriesTheDigestOfItsItems(t *testing.T) {
	result, err := contractgen.Generate(os.DirFS(moduleRoot(t)))
	require.NoError(t, err)
	rows := map[string]contract.Snapshot{}
	for _, row := range result.Index.Surfaces {
		rows[row.ID] = row
	}
	var withDetail int
	for _, snapshot := range result.Snapshots {
		require.Equal(t, contract.ItemsDigest(snapshot.Items), snapshot.Digest, snapshot.ID)
		require.Equal(t, snapshot.Digest, rows[snapshot.ID].Digest, snapshot.ID)
		if len(rows[snapshot.ID].Items) < len(snapshot.Items) {
			withDetail++
			require.NotEqual(t, contract.ItemsDigest(rows[snapshot.ID].Items), rows[snapshot.ID].Digest,
				"the digest of a row is of all the items, not of the row's")
		}
	}
	require.NotZero(t, withDetail, "a surface whose snapshot holds detail that its row leaves out")
}

// An item that is new takes the revision after the committed one, the revision moves once for any number of new items,
// and an item that was there keeps the revision that introduced it.
func TestANewItemTakesTheNextRevisionOnce(t *testing.T) {
	const id = "sdk/capabilities@1"
	root := fstest.MapFS{path.Join(contractgen.SnapshotDir, contract.SnapshotFile(id)): new(snapshotFile(t, id, 3,
		contract.Item{Key: "capability:a", Since: 0}, contract.Item{Key: "capability:b", Since: 2}))}
	result, err := contractgen.GenerateFrom(root, []contractgen.Source{
		fixed("CapabilitiesMajor", "capability:a", "capability:b", "capability:c", "capability:d"),
	})
	require.NoError(t, err)
	got := capabilitiesSnapshot(t, result)
	require.Equal(t, 4, got.Revision)
	require.Equal(t, []contract.Item{
		{Key: "capability:a", Since: 0}, {Key: "capability:b", Since: 2},
		{Key: "capability:c", Since: 4}, {Key: "capability:d", Since: 4},
	}, got.Items)
	require.Empty(t, result.Missing)

	// A second generation against what the first wrote changes nothing.
	again := fstest.MapFS{}
	for name, data := range result.Files {
		again[name] = &fstest.MapFile{Data: data}
	}
	repeat, err := contractgen.GenerateFrom(again, []contractgen.Source{
		fixed("CapabilitiesMajor", "capability:a", "capability:b", "capability:c", "capability:d"),
	})
	require.NoError(t, err)
	require.Equal(t, result.Files[path.Join(contractgen.SnapshotDir, contract.SnapshotFile(id))],
		repeat.Files[path.Join(contractgen.SnapshotDir, contract.SnapshotFile(id))])
}

// An item that the code no longer provides is kept in the snapshot of an unchanged major, with its revision, and is
// reported as missing, so the drift test fails on it and -update never removes it.
func TestAnItemThatLeavesIsKeptAndReported(t *testing.T) {
	const id = "sdk/capabilities@1"
	root := fstest.MapFS{path.Join(contractgen.SnapshotDir, contract.SnapshotFile(id)): new(snapshotFile(t, id, 1,
		contract.Item{Key: "capability:a", Since: 0}, contract.Item{Key: "capability:gone", Since: 1}))}
	result, err := contractgen.GenerateFrom(root, []contractgen.Source{fixed("CapabilitiesMajor", "capability:a")})
	require.NoError(t, err)
	got := capabilitiesSnapshot(t, result)
	require.Equal(t, 1, got.Revision, "no new item, no new revision")
	require.Equal(t, []contract.Item{{Key: "capability:a", Since: 0}, {Key: "capability:gone", Since: 1}}, got.Items)
	require.Equal(t, map[string][]string{id: {"capability:gone"}}, result.Missing)
}

// The snapshot of a surface that is not in the table is an orphan: a bump of a major leaves one behind.
func TestASnapshotWithNoSurfaceIsAnOrphan(t *testing.T) {
	const old = "sdk/capabilities@0"
	data, err := contract.MarshalSnapshot(contract.Snapshot{
		ID: old, Native: "CapabilitiesMajor", Revision: 2, Kind: []string{contract.KindEnum},
		Direction: contract.Produced, Items: []contract.Item{{Key: "capability:a"}},
	})
	require.NoError(t, err)
	root := fstest.MapFS{path.Join(contractgen.SnapshotDir, contract.SnapshotFile(old)): {Data: data}}
	result, err := contractgen.GenerateFrom(root, nil)
	require.NoError(t, err)
	require.Equal(t, []string{path.Join(contractgen.SnapshotDir, contract.SnapshotFile(old))}, result.Orphans)
	require.Zero(t, capabilitiesSnapshot(t, result).Revision, "a new major starts again at revision 0")
}

// A source that names no surface is refused, so a typo cannot drop a generator; a surface read by several sources
// (traits, descriptors and JSON types of one wire) holds the union of what they read.
func TestSourcesMustNameSurfacesOfTheTable(t *testing.T) {
	_, err := contractgen.GenerateFrom(fstest.MapFS{}, []contractgen.Source{fixed("NoSuchMajor", "a:b")})
	require.ErrorContains(t, err, "NoSuchMajor")
	union, err := contractgen.GenerateFrom(fstest.MapFS{}, []contractgen.Source{
		fixed("CapabilitiesMajor", "a:c", "a:b"), fixed("CapabilitiesMajor", "a:a", "a:b"),
	})
	require.NoError(t, err)
	require.Equal(t, []contract.Item{{Key: "a:a"}, {Key: "a:b"}, {Key: "a:c"}}, capabilitiesSnapshot(t, union).Items)
	for _, source := range contractgen.Sources() {
		require.NotEmpty(t, source.Native)
	}
	_, err = contractgen.GenerateFrom(fstest.MapFS{}, []contractgen.Source{fixed("CapabilitiesMajor", "not a key")})
	require.ErrorContains(t, err, "not a kind prefix and a name")
}

// A snapshot folder with a stray file, or a file under another surface's name, is refused: the files are the store.
func TestSnapshotFolderIsStrict(t *testing.T) {
	stray := fstest.MapFS{path.Join(contractgen.SnapshotDir, "notes.txt"): {Data: []byte("x")}}
	_, err := contractgen.GenerateFrom(stray, nil)
	require.ErrorContains(t, err, "not a snapshot file")
	wrong := snapshotFile(t, "sdk/capabilities@1", 0)
	_, err = contractgen.GenerateFrom(fstest.MapFS{path.Join(contractgen.SnapshotDir, "sdk__other@1.json"): &wrong}, nil)
	require.ErrorContains(t, err, "holds the snapshot of")
}
