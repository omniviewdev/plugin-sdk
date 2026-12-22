package contract_test

import (
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// otherDigest is a digest of the format that is not the digest of anything the tests hold.
var otherDigest = "sha256:" + strings.Repeat("ab", 32) //nolint:gochecknoglobals // a constant that cannot be one

// An index holds the structure of a surface and not its detail, so a comparison of two indexes knows only what the
// index says. Without the digest of the whole item set on both sides it says so: partial, never compatible, and never
// newer or older either. A difference it can see stays a difference.
func TestAnIndexComparisonWithoutDigestsIsPartial(t *testing.T) {
	a, b := item("rpc:x.S.A:i->o", 0), item("rpc:x.S.B:i->o", 1)
	cases := map[string]struct {
		this, that contract.Snapshot
		verdict    contract.Verdict
		reason     contract.Reason
	}{
		"the same, neither has a digest": {
			undigested(surfaceOf(resource, 1, a, b)), undigested(surfaceOf(resource, 1, a, b)),
			contract.VerdictPartial, contract.ReasonNoDetail,
		},
		"the same, one has no digest": {
			surfaceOf(resource, 1, a, b), undigested(surfaceOf(resource, 1, a, b)),
			contract.VerdictPartial, contract.ReasonNoDetail,
		},
		"ahead, no digest": {
			undigested(surfaceOf(resource, 0, a)), undigested(surfaceOf(resource, 1, a, b)),
			contract.VerdictPartial, contract.ReasonNoDetail,
		},
		"a revision that adds only detail, no digest": {
			undigested(surfaceOf(resource, 0, a)), undigested(surfaceOf(resource, 1, a)),
			contract.VerdictPartial, contract.ReasonNoDetail,
		},
		"an item that is seen to differ stays incompatible": {
			undigested(surfaceOf(resource, 1, a)), undigested(surfaceOf(resource, 1, b)),
			contract.VerdictIncompatible, contract.ReasonItemsDiffer,
		},
		"an item that is seen to have left stays incompatible": {
			undigested(surfaceOf(resource, 1, a, b)), undigested(surfaceOf(resource, 2, a)),
			contract.VerdictIncompatible, contract.ReasonItemMissing,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			report := contract.CompareIndexes(indexOf(c.this), indexOf(c.that))
			got := verdictOf(t, report, resource)
			require.Equal(t, c.verdict, got.Verdict)
			require.Equal(t, c.reason, got.Reason)
			require.Equal(t, c.verdict, report.Verdict())
			require.NotEqual(t, contract.VerdictCompatible, report.Verdict())
		})
	}
}

// With the digest of the whole item set on both sides, an index says what the detail did: two builds at one revision
// with different detail are incompatible, a revision ahead whose index items are the same is newer when the detail
// changed (and is no revision when it did not), and the same detail is compatible.
func TestADigestSaysWhatTheIndexItemsDoNot(t *testing.T) {
	a := item("rpc:x.S.A:i->o", 0)
	withDigest := func(s contract.Snapshot, digest string) contract.Snapshot {
		s.Digest = digest
		return s
	}
	same := surfaceOf(resource, 1, a)
	cases := map[string]struct {
		this, that contract.Snapshot
		verdict    contract.Verdict
		reason     contract.Reason
	}{
		"the same": {same, same, contract.VerdictCompatible, ""},
		"detail that differs at one revision": {
			same, withDigest(same, otherDigest), contract.VerdictIncompatible, contract.ReasonDetailDiffers,
		},
		"a later revision with a changed digest, that is no proof of an addition": {
			surfaceOf(resource, 1, a), withDigest(surfaceOf(resource, 2, a), otherDigest),
			contract.VerdictPartial, contract.ReasonDetailUnproven,
		},
		"the same, seen from the other side": {
			withDigest(surfaceOf(resource, 2, a), otherDigest), surfaceOf(resource, 1, a),
			contract.VerdictPartial, contract.ReasonDetailUnproven,
		},
		"a surface with no detail items is complete in its row, and ahead means more": {
			surfaceOf(resource, 1, a), surfaceOf(resource, 2, a, item("rpc:x.S.B:i->o", 2)),
			contract.VerdictNewer, contract.ReasonAdditions,
		},
		"a later revision, the same detail": {
			surfaceOf(resource, 1, a), withDigest(surfaceOf(resource, 2, a), surfaceOf(resource, 1, a).Digest),
			contract.VerdictIncompatible, contract.ReasonRevision,
		},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			report := contract.CompareIndexes(indexOf(c.this), indexOf(c.that))
			got := verdictOf(t, report, resource)
			require.Equal(t, c.verdict, got.Verdict)
			require.Equal(t, c.reason, got.Reason)
			require.Equal(t, c.verdict, report.Verdict())
		})
	}
}

// rowOf is the row of an index for a surface that holds detail: the structure, and the digest of all of it.
func rowOf(snapshot contract.Snapshot) contract.Snapshot {
	row := snapshot
	row.Items = nil
	for _, item := range snapshot.Items {
		if !contract.IsDetail(item.Key) {
			row.Items = append(row.Items, item)
		}
	}
	return row
}

// A changed digest at a later revision proves that the detail is different, not that it only grew: a detail item that
// was removed or replaced while the revision advanced looks the same from the index. From indexes alone that is
// partial; with the files, which hold the detail, it is seen.
func TestAChangedDigestIsNotProofOfAnAddition(t *testing.T) {
	structure := item("rpc:x.S.A:i->o", 0)
	detail := item("field:x.M.f=1:singular:string:json=f", 0)
	replaced := item("field:x.M.f=1:singular:int32:json=f", 1)
	more := item("field:x.M.g=2:singular:string:json=g", 1)
	newStructure := item("rpc:x.S.B:i->o", 1)

	base := surfaceOf("sdk/a@1", 0, detail, structure)
	grew := surfaceOf("sdk/a@1", 1, detail, more, structure)
	swapped := surfaceOf("sdk/a@1", 1, replaced, structure)
	dropped := surfaceOf("sdk/a@1", 1, structure)
	swappedWithNew := surfaceOf("sdk/a@1", 1, replaced, structure, newStructure)

	for name, c := range map[string]struct {
		later contract.Snapshot
		want  contract.Verdict
	}{
		"detail added":                        {grew, contract.VerdictPartial},
		"detail replaced":                     {swapped, contract.VerdictPartial},
		"detail removed":                      {dropped, contract.VerdictPartial},
		"detail replaced and structure added": {swappedWithNew, contract.VerdictPartial},
	} {
		t.Run(name, func(t *testing.T) {
			report := contract.CompareIndexes(indexOf(rowOf(base)), indexOf(rowOf(c.later)))
			require.Equal(t, c.want, report.Verdict())
			require.NotEqual(t, contract.VerdictNewer, verdictOf(t, report, "sdk/a@1").Verdict)
			back := contract.CompareIndexes(indexOf(rowOf(c.later)), indexOf(rowOf(base)))
			require.NotEqual(t, contract.VerdictOlder, back.Verdict())
		})
	}

	// With the files the detail is seen: added is newer, and replaced or removed is an item that left.
	file := func(s contract.Snapshot) fstest.MapFS {
		data, err := contract.MarshalSnapshot(s)
		require.NoError(t, err)
		return fstest.MapFS{contract.SnapshotFile(s.ID): {Data: data}}
	}
	require.Equal(t, contract.VerdictNewer, contract.CompareFolders(file(base), file(grew)).Verdict())
	require.Equal(t, contract.VerdictIncompatible, contract.CompareFolders(file(base), file(swapped)).Verdict())
	require.Equal(t, contract.VerdictIncompatible, contract.CompareFolders(file(base), file(dropped)).Verdict())
}

// One partial surface makes the two builds partial, unless a surface is unreadable or incompatible, which is certain.
func TestPartialIsThePartOfTheOverallVerdict(t *testing.T) {
	a := item("rpc:x.S.A:i->o", 0)
	known, unknown := surfaceOf("sdk/a@1", 1, a), undigested(surfaceOf("sdk/b@1", 1, a))
	report := contract.CompareIndexes(indexOf(known, unknown), indexOf(known, unknown))
	require.Equal(t, contract.VerdictCompatible, verdictOf(t, report, "sdk/a@1").Verdict)
	require.Equal(t, contract.VerdictPartial, report.Verdict())

	broken := surfaceOf("sdk/c@1", 1, a)
	broken.Items = []contract.Item{{Key: "has space", Since: 0}}
	report = contract.CompareIndexes(indexOf(known, unknown, broken), indexOf(known, unknown, broken))
	require.Equal(t, contract.VerdictUnreadable, report.Verdict())

	other := undigested(surfaceOf("sdk/b@1", 1, item("rpc:x.S.B:i->o", 0)))
	require.Equal(t, contract.VerdictIncompatible,
		contract.CompareIndexes(indexOf(known, unknown), indexOf(known, other)).Verdict())
}

// A digest is of a form, and a snapshot file that carries one carries the digest of its own items: a file whose items
// were edited, or whose digest was, is unreadable.
func TestADigestIsCheckedWhereItCanBe(t *testing.T) {
	a := item("rpc:x.S.A:i->o", 0)
	file := func(s contract.Snapshot) *fstest.MapFile {
		data, err := contract.MarshalSnapshot(s)
		require.NoError(t, err)
		return &fstest.MapFile{Data: data}
	}
	good := surfaceOf("sdk/a@1", 0, a)
	require.NoError(t, contract.ValidateSnapshot(good))

	for name, digest := range map[string]string{
		"another form":      "md5:" + strings.Repeat("a", 32),
		"upper case":        "sha256:" + strings.Repeat("A", 64),
		"too short":         "sha256:abc",
		"a markup":          "sha256:" + strings.Repeat("a", 63) + "\n",
		"of other items":    otherDigest,
		"a secret as value": "secret-token-123",
	} {
		t.Run(name, func(t *testing.T) {
			bad := good
			bad.Digest = digest
			err := contract.ValidateSnapshot(bad)
			require.ErrorIs(t, err, contract.ErrInvalid)
			require.NotContains(t, err.Error(), "secret-token-123")
			folder := fstest.MapFS{contract.SnapshotFile("sdk/a@1"): file(bad)}
			okFolder := fstest.MapFS{contract.SnapshotFile("sdk/a@1"): file(good)}
			require.Equal(t, contract.VerdictUnreadable, contract.CompareFolders(folder, okFolder).Verdict())
			// In an index the digest is of the items the index leaves out, so only its form is checked.
			wellFormed := strings.HasPrefix(digest, "sha256:") && len(digest) == len("sha256:")+64 &&
				strings.Trim(digest[len("sha256:"):], "0123456789abcdef") == ""
			verdict := contract.CompareIndexes(indexOf(bad), indexOf(good)).Verdict()
			if wellFormed {
				require.NotEqual(t, contract.VerdictUnreadable, verdict)
			} else {
				require.Equal(t, contract.VerdictUnreadable, verdict)
			}
		})
	}
}

// A verdict is written for a log with the id and the item in quotes, escaped to ASCII, and bounded: nothing that
// reaches a line of a log through it can end the line or write a control or bidirectional character.
func TestAVerdictIsWrittenEscapedAndBounded(t *testing.T) {
	text := contract.SurfaceVerdict{
		ID: "sdk/a@1\n", Verdict: contract.VerdictIncompatible, Reason: contract.ReasonItemMissing,
		Item: "capability:\x1b[31m\u202e\u00e9" + strings.Repeat("x", 1000),
	}.String()
	require.NotContains(t, text, "\n")
	require.NotContains(t, text, "\x1b")
	require.NotContains(t, text, "\u202e")
	require.NotContains(t, text, "\u00e9")
	require.LessOrEqual(t, len(text), 400)
	require.Equal(t, `incompatible (item-missing) "sdk/a@1\n" "capability:\x1b[31m\u202e\u00e9`,
		text[:len(`incompatible (item-missing) "sdk/a@1\n" "capability:\x1b[31m\u202e\u00e9`)])
	require.Equal(t, `compatible`, contract.SurfaceVerdict{Verdict: contract.VerdictCompatible}.String())
}

// The digest is of the keys and revisions of the items, in order, and of nothing else.
func TestItemsDigest(t *testing.T) {
	a, b := item("rpc:x.S.A:i->o", 0), item("rpc:x.S.B:i->o", 1)
	first, second := []contract.Item{a, b}, []contract.Item{a, b}
	require.Equal(t, contract.ItemsDigest(first), contract.ItemsDigest(second), "deterministic")
	require.Equal(t, contract.ItemsDigest(nil), contract.ItemsDigest([]contract.Item{}), "no items, nil or empty")
	seen := map[string]string{}
	for name, items := range map[string][]contract.Item{
		"none":          nil,
		"one":           {a},
		"two":           {a, b},
		"a key changed": {a, item("rpc:x.S.C:i->o", 1)},
		"a since moved": {a, item(b.Key, 2)},
		"joined":        {item(a.Key+" 0\n"+b.Key, 1)},
	} {
		digest := contract.ItemsDigest(items)
		require.Regexp(t, `^sha256:[0-9a-f]{64}$`, digest)
		require.NotContains(t, seen, digest, "%s and %s", name, seen[digest])
		seen[digest] = name
	}
}

// A folder holds the detail, so two builds at one revision with different detail are incompatible and a revision that
// adds detail only is newer: the question that an index with no digest cannot answer.
func TestFoldersSeeDetailThatAnIndexOnlyFingerprints(t *testing.T) {
	structure := item("rpc:x.S.A:i->o", 0)
	detail := item("field:x.M.f=1:singular:string:json=f", 0)
	more := item("field:x.M.g=2:singular:string:json=g", 1)
	other := item("field:x.M.h=3:singular:string:json=h", 1)
	file := func(s contract.Snapshot) *fstest.MapFile {
		data, err := contract.MarshalSnapshot(s)
		require.NoError(t, err)
		return &fstest.MapFile{Data: data}
	}
	folder := func(s contract.Snapshot) fstest.MapFS {
		return fstest.MapFS{contract.SnapshotFile(s.ID): file(s)}
	}
	base := surfaceOf("sdk/a@1", 0, detail, structure)
	moreDetail := surfaceOf("sdk/a@1", 1, detail, more, structure)
	otherDetail := surfaceOf("sdk/a@1", 1, detail, other, structure)

	require.Equal(t, contract.VerdictNewer, contract.CompareFolders(folder(base), folder(moreDetail)).Verdict())
	require.Equal(t, contract.VerdictOlder, contract.CompareFolders(folder(moreDetail), folder(base)).Verdict())
	report := contract.CompareFolders(folder(moreDetail), folder(otherDetail))
	require.Equal(t, contract.VerdictIncompatible, report.Verdict())
	require.Equal(t, more.Key, verdictOf(t, report, "sdk/a@1").Item)
	// A folder needs no digest: its files hold what the digest summarises.
	require.Equal(t, contract.VerdictCompatible,
		contract.CompareFolders(folder(undigested(base)), folder(undigested(base))).Verdict())
}
