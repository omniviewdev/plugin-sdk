package contract_test

import (
	"io/fs"
	"math/rand/v2"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// surfaceOf is a snapshot of a surface of the table, with the items given as key and revision pairs, and the digest
// that the generator writes for them.
func surfaceOf(id string, revision int, items ...contract.Item) contract.Snapshot {
	return contract.Snapshot{
		ID: id, Native: "Native", Revision: revision, Kind: []string{contract.KindProto},
		Direction: contract.Both, Digest: contract.ItemsDigest(items), Items: items,
	}
}

// undigested is a snapshot as an older generator wrote it: with no digest.
func undigested(snapshot contract.Snapshot) contract.Snapshot {
	snapshot.Digest = ""
	return snapshot
}

func indexOf(surfaces ...contract.Snapshot) contract.Index {
	return contract.Index{
		Format: contract.IndexFormat, Surfaces: surfaces,
		Build: contract.Build{Owner: contract.IndexOwnerSDK, Version: "dev"},
	}
}

func item(key string, since int) contract.Item { return contract.Item{Key: key, Since: since} }

// verdictOf is the verdict of one surface of a report.
func verdictOf(t *testing.T, report contract.Report, id string) contract.SurfaceVerdict {
	t.Helper()
	for _, surface := range report.Surfaces {
		if surface.ID == id {
			return surface
		}
	}
	require.FailNow(t, "no verdict for "+id)
	return contract.SurfaceVerdict{}
}

const resource = "sdk/resource@5"

// The verdict of one surface, from this build to that one, is explicit: the same, ahead (that provides all this does
// and more, at a later revision), behind (the reverse), or incompatible with the item and the reason named.
func TestCompareVerdictsOfOneSurface(t *testing.T) {
	a, b, c := item("rpc:x.S.A:i->o", 0), item("rpc:x.S.B:i->o", 1), item("rpc:x.S.C:i->o", 2)
	cases := map[string]struct {
		this, that contract.Snapshot
		verdict    contract.Verdict
		reason     contract.Reason
		named      string
	}{
		"the same": {surfaceOf(resource, 2, a, b, c), surfaceOf(resource, 2, a, b, c), contract.VerdictCompatible, "", ""},
		"that is ahead": {
			surfaceOf(resource, 1, a, b), surfaceOf(resource, 2, a, b, c), contract.VerdictNewer, contract.ReasonAdditions, "",
		},
		"that is behind": {
			surfaceOf(resource, 2, a, b, c), surfaceOf(resource, 1, a, b), contract.VerdictOlder, contract.ReasonAdditions, "",
		},
		"an item that left, at a later revision": {
			surfaceOf(resource, 1, a, b), surfaceOf(resource, 2, a), contract.VerdictIncompatible,
			contract.ReasonItemMissing, b.Key,
		},
		"an item that this lacks, at an earlier revision": {
			surfaceOf(resource, 2, a, b, c), surfaceOf(resource, 1, a, b, item("rpc:x.S.D:i->o", 1)),
			contract.VerdictIncompatible, contract.ReasonItemMissing, "rpc:x.S.D:i->o",
		},
		"two builds that added different items at one revision": {
			surfaceOf(resource, 2, a, b), surfaceOf(resource, 2, a, c), contract.VerdictIncompatible,
			contract.ReasonItemsDiffer, b.Key,
		},
		"an item with another history": {
			surfaceOf(resource, 2, a, b), surfaceOf(resource, 2, a, item(b.Key, 0)), contract.VerdictIncompatible,
			contract.ReasonHistory, b.Key,
		},
		"an item that is new there and says it is old": {
			surfaceOf(resource, 2, a), surfaceOf(resource, 3, a, item("rpc:x.S.E:i->o", 1)), contract.VerdictIncompatible,
			contract.ReasonHistory, "rpc:x.S.E:i->o",
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			report := contract.CompareIndexes(indexOf(c.this), indexOf(c.that))
			got := verdictOf(t, report, resource)
			require.Equal(t, c.verdict, got.Verdict)
			require.Equal(t, c.reason, got.Reason)
			require.Equal(t, c.named, got.Item)
			require.Equal(t, c.verdict, report.Verdict())
			require.NoError(t, report.Err)
		})
	}
}

// A surface that another build has with another major is incompatible, and both ids are named; a surface that only one
// build has is that build being ahead or behind, unless the other has a major of it that this one does not.
func TestCompareMajorsAndAbsentSurfaces(t *testing.T) {
	report := contract.CompareIndexes(indexOf(surfaceOf("sdk/resource@5", 1)), indexOf(surfaceOf("sdk/resource@4", 1)))
	require.Equal(t, contract.VerdictIncompatible, report.Verdict())
	require.Equal(t, contract.ReasonMajor, verdictOf(t, report, "sdk/resource@5").Reason)
	require.Equal(t, contract.ReasonMajor, verdictOf(t, report, "sdk/resource@4").Reason)

	a, b := surfaceOf("sdk/a@1", 0), surfaceOf("sdk/b@1", 0)
	onlyThis := contract.CompareIndexes(indexOf(a, b), indexOf(a))
	require.Equal(t, contract.VerdictCompatible, verdictOf(t, onlyThis, "sdk/a@1").Verdict)
	require.Equal(t, contract.VerdictOlder, verdictOf(t, onlyThis, "sdk/b@1").Verdict)
	require.Equal(t, contract.ReasonSurfaceAbsent, verdictOf(t, onlyThis, "sdk/b@1").Reason)
	require.Equal(t, contract.VerdictOlder, onlyThis.Verdict())

	onlyThat := contract.CompareIndexes(indexOf(a), indexOf(a, b))
	require.Equal(t, contract.VerdictNewer, verdictOf(t, onlyThat, "sdk/b@1").Verdict)
	require.Equal(t, contract.VerdictNewer, onlyThat.Verdict())

	// Two majors of one name, as sdk/logs has: a build with one of them is behind a build with both, not at odds.
	both := indexOf(surfaceOf("sdk/logs@1", 0), surfaceOf("sdk/logs@2", 0))
	one := indexOf(surfaceOf("sdk/logs@1", 0))
	older := contract.CompareIndexes(both, one)
	require.Equal(t, contract.VerdictOlder, verdictOf(t, older, "sdk/logs@2").Verdict)
	require.Equal(t, contract.VerdictOlder, older.Verdict())
	require.Equal(t, contract.VerdictNewer, contract.CompareIndexes(one, both).Verdict())
}

// Ahead on one surface and behind on another is mixed, and any incompatible surface is incompatible.
func TestCompareOverallVerdict(t *testing.T) {
	first, second := item("rpc:x.S.A:i->o", 0), item("rpc:x.S.B:i->o", 2)
	a1, a2 := surfaceOf("sdk/a@1", 1, first), surfaceOf("sdk/a@1", 2, first, second)
	b1, b2 := surfaceOf("sdk/b@1", 1, first), surfaceOf("sdk/b@1", 2, first, second)
	require.Equal(t, contract.VerdictMixed, contract.CompareIndexes(indexOf(a1, b2), indexOf(a2, b1)).Verdict())
	require.Equal(t, contract.VerdictNewer, contract.CompareIndexes(indexOf(a1, b1), indexOf(a2, b2)).Verdict())
	broken := surfaceOf("sdk/a@1", 2, item("rpc:x.S.Z:i->o", 0))
	require.Equal(t, contract.VerdictIncompatible, contract.CompareIndexes(indexOf(a2, b1), indexOf(broken, b2)).Verdict())
}

// The build's version and commit say nothing of compatibility: the committed index says dev, and a release stamps its
// own.
func TestCompareIgnoresTheBuildVersion(t *testing.T) {
	this := indexOf(surfaceOf(resource, 1, item("rpc:x.S.A:i->o", 0)))
	that := indexOf(surfaceOf(resource, 1, item("rpc:x.S.A:i->o", 0)))
	that.Build = contract.Build{Owner: contract.IndexOwnerSDK, Version: "v9.9.9", Commit: "0123456789abcdef"}
	require.Equal(t, contract.VerdictCompatible, contract.CompareIndexes(this, that).Verdict())
	that.Build = contract.Build{Owner: "host", Version: "1"}
	require.Equal(t, contract.VerdictCompatible, contract.CompareIndexes(this, that).Verdict(),
		"the owner is not compatibility either")
}

// Whatever a build puts in an index, the comparison never says compatible on a surface it could not read, never names
// what it did not accept, and repeats nothing of it.
func TestCompareNeverCallsAnUnreadableSurfaceCompatible(t *testing.T) {
	good := item("rpc:x.S.A:i->o", 0)
	hostile := []string{"secret-token-123", "\x1b[31mred", "\u202eevil", "bad\nkey"}
	cases := map[string]contract.Snapshot{
		"an id that is not an id":       surfaceOf("sdk/resource@05", 1, good),
		"an id with a control":          surfaceOf("sdk/res\x1bource@5", 1, good),
		"an item with a newline":        surfaceOf(resource, 1, item("rpc:x\ny", 0)),
		"an item with a bidi mark":      surfaceOf(resource, 1, item("rpc:x\u202ey", 0)),
		"an item with a control":        surfaceOf(resource, 1, item("rpc:\x1b[31mred", 0)),
		"an item without a kind":        surfaceOf(resource, 1, item("nokind", 0)),
		"an item with a space":          surfaceOf(resource, 1, item("rpc:a b", 0)),
		"an item that is not UTF-8":     surfaceOf(resource, 1, item("rpc:\xff\xfe", 0)),
		"an item as long as a document": surfaceOf(resource, 1, item("rpc:"+strings.Repeat("x", 100000), 0)),
		"items out of order":            surfaceOf(resource, 1, item("rpc:b", 0), item("rpc:a", 0)),
		"an item twice":                 surfaceOf(resource, 1, item("rpc:a", 0), item("rpc:a", 0)),
		"a since above the revision":    surfaceOf(resource, 1, item("rpc:a", 2)),
		"a negative since":              surfaceOf(resource, 1, item("rpc:a", -1)),
		"a negative revision":           surfaceOf(resource, -1),
		"a revision past the bound":     surfaceOf(resource, 1<<40),
		"no kind":                       {ID: resource, Native: "N", Direction: contract.Both},
		"a kind that is not one": {
			ID: resource, Native: "N", Kind: []string{"secret-token-123"}, Direction: contract.Both,
		},
		"a kind twice": {
			ID: resource, Native: "N", Kind: []string{"proto", "proto"}, Direction: contract.Both,
		},
		"a direction that is not one": {ID: resource, Native: "N", Kind: []string{"proto"}, Direction: "secret-token-123"},
		"no native":                   {ID: resource, Kind: []string{"proto"}, Direction: contract.Both},
	}
	for name, bad := range cases {
		t.Run(name, func(t *testing.T) {
			for _, report := range []contract.Report{
				contract.CompareIndexes(indexOf(surfaceOf(resource, 1, good)), indexOf(bad)),
				contract.CompareIndexes(indexOf(bad), indexOf(surfaceOf(resource, 1, good))),
				contract.CompareIndexes(indexOf(bad), indexOf(bad)),
			} {
				require.Equal(t, contract.VerdictUnreadable, report.Verdict())
				requireValueFree(t, report, hostile)
			}
		})
	}

	// The other surfaces of the same index are still read, and the unreadable one is named when its id is fit to name.
	report := contract.CompareIndexes(
		indexOf(surfaceOf("sdk/a@1", 0), surfaceOf(resource, 1, good)),
		indexOf(surfaceOf("sdk/a@1", 0), surfaceOf(resource, 1, item("bad\nkey", 0))))
	require.Equal(t, contract.VerdictCompatible, verdictOf(t, report, "sdk/a@1").Verdict)
	require.Equal(t, contract.VerdictUnreadable, verdictOf(t, report, resource).Verdict)
	require.Equal(t, contract.VerdictUnreadable, report.Verdict())

	// An id that is not fit to name is counted and not named.
	base := surfaceOf("sdk/a@1", 0)
	unnamed := contract.CompareIndexes(indexOf(base), indexOf(base, surfaceOf("\x1b[31m", 0)))
	require.Equal(t, contract.VerdictUnreadable, unnamed.Verdict())
	require.Contains(t, unnamed.Surfaces,
		contract.SurfaceVerdict{Verdict: contract.VerdictUnreadable, Reason: contract.ReasonUnreadable})
}

// requireValueFree is that no surface of a report is compatible, and that no text of it holds a byte that the input
// had and the format does not allow.
func requireValueFree(t *testing.T, report contract.Report, hostile []string) {
	t.Helper()
	for _, surface := range report.Surfaces {
		require.NotEqual(t, contract.VerdictCompatible, surface.Verdict, "%+v", surface)
		for _, text := range []string{surface.ID, surface.Item, string(surface.Reason), string(surface.Verdict)} {
			for _, word := range hostile {
				require.NotContains(t, text, word)
			}
			require.NotContains(t, text, "\xff")
		}
	}
	if report.Err != nil {
		for _, word := range hostile {
			require.NotContains(t, report.Err.Error(), word)
		}
	}
}

// A surface twice in one index is unreadable: two answers to one question.
func TestCompareRefusesASurfaceTwice(t *testing.T) {
	twice := indexOf(surfaceOf(resource, 1), surfaceOf(resource, 2))
	report := contract.CompareIndexes(indexOf(surfaceOf(resource, 1)), twice)
	require.Equal(t, contract.VerdictUnreadable, verdictOf(t, report, resource).Verdict)
}

// The header of an index is checked as well: the format, the owner, and a version and a commit that are text of the
// size and the kind that a build writes. An index that fails any of them answers nothing and is never compatible.
func TestCompareChecksTheHeader(t *testing.T) {
	good := indexOf(surfaceOf(resource, 1))
	for name, mutate := range map[string]func(*contract.Index){
		"another format":           func(i *contract.Index) { i.Format = "omniview.contract-index/v2" },
		"another owner":            func(i *contract.Index) { i.Build.Owner = "somebody" },
		"no version":               func(i *contract.Index) { i.Build.Version = "" },
		"a version with a control": func(i *contract.Index) { i.Build.Version = "1.0\x1b[31m" },
		"a long version":           func(i *contract.Index) { i.Build.Version = strings.Repeat("v", 1000) },
		"a commit that is not":     func(i *contract.Index) { i.Build.Commit = "not-a-commit" },
		"too many surfaces": func(i *contract.Index) {
			i.Surfaces = make([]contract.Snapshot, contract.MaxSurfaces+1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			bad := good
			mutate(&bad)
			for _, report := range []contract.Report{contract.CompareIndexes(good, bad), contract.CompareIndexes(bad, good)} {
				require.Equal(t, contract.VerdictUnreadable, report.Verdict())
				require.Error(t, report.Err)
				require.Empty(t, report.Surfaces, "an index with a bad header answers nothing")
			}
		})
	}
}

// Two comparisons of the same builds are the same report, whatever order the surfaces are in.
func TestCompareIsDeterministic(t *testing.T) {
	var surfaces []contract.Snapshot
	for _, id := range []string{"sdk/a@1", "sdk/b@2", "sdk/c@1", "sdk/d@3", "sdk/e@1"} {
		surfaces = append(surfaces, surfaceOf(id, 1, item("rpc:x.S.A:i->o", 0)))
	}
	that := indexOf(surfaces[:3]...)
	want := contract.CompareIndexes(indexOf(surfaces...), that)
	for seed := range uint64(8) {
		shuffled := slicesClone(surfaces)
		shuffler := rand.New(rand.NewPCG(seed, seed+1))
		shuffler.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		require.Equal(t, want, contract.CompareIndexes(indexOf(shuffled...), that), "seed %d", seed)
	}
	for i := 1; i < len(want.Surfaces); i++ {
		require.Less(t, want.Surfaces[i-1].ID, want.Surfaces[i].ID)
	}
}

func slicesClone(in []contract.Snapshot) []contract.Snapshot {
	return append([]contract.Snapshot(nil), in...)
}

// Index documents are read by the strict, capped reader first, and a document that it refuses is unreadable, with an
// error that holds none of it.
func TestCompareDocuments(t *testing.T) {
	embedded := []byte(contract.EmbeddedIndex())
	const header = `{"format":"omniview.contract-index/v1","build":{"owner":"sdk","version":"dev"}`
	same := contract.CompareDocuments(embedded, embedded)
	require.NoError(t, same.Err)
	require.Equal(t, contract.VerdictCompatible, same.Verdict(), "this build is compatible with itself")
	require.Len(t, same.Surfaces, len(contract.Surfaces()))

	for name, document := range map[string][]byte{
		"too large":          append([]byte(`{"format":"x"}`), make([]byte, contract.MaxIndexBytes)...),
		"an unknown member":  []byte(header + `,"surfaces":[],"secret-token-123":1}`),
		"a member in a case": []byte(strings.Replace(header, `"format"`, `"Format"`, 1) + `,"surfaces":[]}`),
		"two values":         append(append([]byte{}, embedded...), embedded...),
		"not JSON":           []byte("secret-token-123"),
		"empty":              nil,
	} {
		for _, report := range []contract.Report{
			contract.CompareDocuments(embedded, document), contract.CompareDocuments(document, embedded),
		} {
			require.Equal(t, contract.VerdictUnreadable, report.Verdict(), name)
			require.Error(t, report.Err, name)
			require.NotContains(t, report.Err.Error(), "secret-token-123", name)
			require.Empty(t, report.Surfaces, name)
		}
	}

	// A hand edit that drops an item of the embedded index is named.
	edited := strings.Replace(string(embedded), `"key": "capability:log"`, `"key": "capability:log!"`, 1)
	report := contract.CompareDocuments(embedded, []byte(edited))
	require.Equal(t, contract.VerdictIncompatible, report.Verdict())
	got := verdictOf(t, report, "sdk/capabilities@1")
	require.Equal(t, "capability:log", got.Item)
}

// The detail of a surface is in its snapshot file, and two folders of snapshots are compared the same way: file by
// file, through the capped strict reader, with a file that cannot be read an unreadable surface and never a compatible
// one, and a file that one side lacks an absent surface.
func TestCompareFolders(t *testing.T) {
	file := func(snapshot contract.Snapshot) *fstest.MapFile {
		data, err := contract.MarshalSnapshot(snapshot)
		require.NoError(t, err)
		return &fstest.MapFile{Data: data}
	}
	detail := item("field:x.M.f=1:singular:string:json=f", 0)
	more := item("field:x.M.g=2:singular:string:json=g", 1)
	this := fstest.MapFS{
		contract.SnapshotFile("sdk/a@1"): file(surfaceOf("sdk/a@1", 1, detail, more)),
		contract.SnapshotFile("sdk/b@1"): file(surfaceOf("sdk/b@1", 0)),
		contract.SnapshotFile("sdk/c@1"): file(surfaceOf("sdk/c@1", 0)),
	}
	that := fstest.MapFS{
		contract.SnapshotFile("sdk/a@1"): file(surfaceOf("sdk/a@1", 0, detail)),
		contract.SnapshotFile("sdk/b@1"): {Data: []byte(`{"id":"sdk/b@1","secret-token-123":1}`)},
		contract.SnapshotFile("sdk/d@1"): file(surfaceOf("sdk/d@1", 0)),
	}
	report := contract.CompareFolders(this, that)
	require.NoError(t, report.Err)
	require.Equal(t, contract.VerdictOlder, verdictOf(t, report, "sdk/a@1").Verdict, "a detail item is compared too")
	require.Equal(t, contract.VerdictUnreadable, verdictOf(t, report, "sdk/b@1").Verdict)
	require.Equal(t, contract.VerdictOlder, verdictOf(t, report, "sdk/c@1").Verdict)
	require.Equal(t, contract.VerdictNewer, verdictOf(t, report, "sdk/d@1").Verdict)
	require.Equal(t, contract.VerdictUnreadable, report.Verdict())
	for _, surface := range report.Surfaces {
		require.NotContains(t, string(surface.Reason)+surface.Item, "secret-token-123")
	}

	// A folder that is the same is compatible, and a removal in a detail item is named.
	require.Equal(t, contract.VerdictCompatible, contract.CompareFolders(this, this).Verdict())
	removed := fstest.MapFS{
		contract.SnapshotFile("sdk/a@1"): file(surfaceOf("sdk/a@1", 2, more)),
		contract.SnapshotFile("sdk/b@1"): this[contract.SnapshotFile("sdk/b@1")],
		contract.SnapshotFile("sdk/c@1"): this[contract.SnapshotFile("sdk/c@1")],
	}
	got := verdictOf(t, contract.CompareFolders(this, removed), "sdk/a@1")
	require.Equal(t, contract.VerdictIncompatible, got.Verdict)
	require.Equal(t, detail.Key, got.Item)
}

// A folder is read through a bound on the number of files and on the bytes of each, before anything is allocated for
// them: a folder of any size costs at most that much.
func TestCompareFoldersAreBounded(t *testing.T) {
	many := fstest.MapFS{}
	for i := range contract.MaxSurfaces + 5 {
		id := "sdk/s" + strings.Repeat("a", i%7) + "@" + strings.Repeat("1", 1+i/7)
		many[contract.SnapshotFile(id)] = &fstest.MapFile{Data: []byte("{}")}
	}
	report := contract.CompareFolders(many, fstest.MapFS{})
	require.Equal(t, contract.VerdictUnreadable, report.Verdict())
	require.Error(t, report.Err)

	// A file that the listing says is small and is not: it is read through the limit of a snapshot.
	var read int
	grown := leakyFS{
		MapFS: fstest.MapFS{contract.SnapshotFile("sdk/a@1"): {Data: []byte("{}")}},
		read:  &read, size: 2 * contract.MaxSnapshotBytes,
	}
	report = contract.CompareFolders(grown, fstest.MapFS{})
	require.NoError(t, report.Err)
	require.Equal(t, contract.VerdictUnreadable, report.Verdict())
	require.Positive(t, read)
	require.LessOrEqual(t, read, contract.MaxSnapshotBytes+1)

	// A name that is not the file of a snapshot is unreadable, and not named.
	odd := fstest.MapFS{"not a snapshot.json": {Data: []byte("{}")}, "dir": {Mode: fs.ModeDir}}
	require.Equal(t, contract.VerdictUnreadable, contract.CompareFolders(odd, fstest.MapFS{}).Verdict())
}

// The snapshots of this build are readable by every rule above: the embedded folder is compatible with itself, and the
// rules accept every snapshot the generator wrote.
func TestTheEmbeddedSnapshotsAreCompatibleWithThemselves(t *testing.T) {
	folder := contract.EmbeddedSnapshots()
	report := contract.CompareFolders(folder, folder)
	require.NoError(t, report.Err)
	require.Equal(t, contract.VerdictCompatible, report.Verdict())
	require.Len(t, report.Surfaces, len(contract.Surfaces()))
	for _, surface := range contract.Surfaces() {
		snapshot, err := contract.EmbeddedSnapshot(surface.ID)
		require.NoError(t, err)
		require.NoError(t, contract.ValidateSnapshot(snapshot), surface.ID)
	}
}
