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

// A file that is there and has no bytes is a defective archive, not an archive with no file: it is refused, where a
// missing file is K007. Only no document at all (nil) is absence.
func TestAPresentEmptyDocumentIsNotAbsent(t *testing.T) {
	plugin := contract.Plugin{ID: "p", Version: "1"}
	for name, document := range map[string][]byte{
		"empty":      {},
		"whitespace": []byte(" \n"),
		"one byte":   []byte("{"),
	} {
		report := contract.CheckDocument(plugin, document, hostIndex(contract.Both))
		require.Equal(t, []string{"contract.facts-invalid error"}, rulesOf(report), name)
		require.True(t, report.Refused(), name)
	}
	report := contract.CheckDocument(plugin, nil, hostIndex(contract.Both))
	require.Equal(t, []string{"K007 info"}, rulesOf(report))
	require.False(t, report.Refused())
}

// Negotiation is a fact of the index and not of the prefix of a key. Against an older host, a trait that the index
// marks (negotiated:trait:<name>, written by the generator from the code that knows) is lost and the plugin loads
// (warning); every other trait, every capability and a trait that no index knows are refused (error). The same in each
// direction of the host's surface.
func TestNegotiationIsDataOfTheIndex(t *testing.T) {
	type cell struct {
		use      contract.Use
		findings []string
		verdict  contract.VerifyVerdict
	}
	cells := map[string]cell{
		"a resource trait the index marks": {
			use("sdk/resource@5", 0, "trait:derivedFacts"), []string{"K004 warning"}, contract.VerifyPass,
		},
		"another marked resource trait": {
			use("sdk/resource@5", 0, "trait:mutationPatch"), []string{"K004 warning"}, contract.VerifyPass,
		},
		"a resource trait that every host knows": {
			use("sdk/resource@5", 0, "trait:connections"), []string{"K004 error"}, contract.VerifyFail,
		},
		"a trait that no index knows": {
			use("sdk/resource@5", 0, "trait:aFutureTrait"), []string{"K004 error"}, contract.VerifyFail,
		},
		"a credential extension the index marks": {
			use("sdk/credential@1", 0, "trait:credential.target.v1"), []string{"K004 warning"}, contract.VerifyPass,
		},
		"a credential extension a declaration can need: parameters": {
			use("sdk/credential@1", 0, "trait:credential.parameters.v1"), []string{"K004 error"}, contract.VerifyFail,
		},
		"a credential extension a declaration can need: the AWS type": {
			use("sdk/credential@1", 0, "trait:credential.aws-credentials.v1"), []string{"K004 error"}, contract.VerifyFail,
		},
		"a credential role": {
			use("sdk/credential@1", 0, "trait:credential.material.v1"), []string{"K004 error"}, contract.VerifyFail,
		},
		"a capability": {
			use("sdk/capabilities@1", 0, "capability:agent"), []string{"K004 error"}, contract.VerifyFail,
		},
		"a capability that no index knows": {
			use("sdk/capabilities@1", 0, "capability:aFutureOne"), []string{"K004 error"}, contract.VerifyFail,
		},
		"marked traits and a newer revision": {
			use("sdk/resource@5", 9, "trait:derivedFacts", "trait:mutationPatch"),
			[]string{"K003 warning", "K004 warning", "K004 warning"}, contract.VerifyPass,
		},
		"a newer revision that one unmarked item needs": {
			use("sdk/resource@5", 9, "trait:derivedFacts", "trait:connections"),
			[]string{"K003 error", "K004 error", "K004 warning"}, contract.VerifyFail,
		},
		"a newer revision with no item": {use("sdk/resource@5", 9), []string{"K003 error"}, contract.VerifyFail},
	}
	for _, direction := range []string{contract.Provided, contract.Produced, contract.Both} {
		older := func(id string) contract.Snapshot {
			row := surfaceOf(id, 1)
			row.Direction = direction
			return row
		}
		host := indexOf(older("sdk/resource@5"), older("sdk/credential@1"), older("sdk/capabilities@1"))
		for name, c := range cells {
			t.Run(direction+"/"+name, func(t *testing.T) {
				report := contract.Check(factsOf(c.use), host)
				require.Equal(t, c.findings, rulesOf(report))
				require.Equal(t, c.verdict, report.Verdict)
			})
		}
	}
}

// The negotiated: kind is reserved metadata of the index. A plugin's facts that hold such a key, whether it names a
// marker that exists or not, are not facts of the format: refused as invalid, never skipped, so a plugin cannot list
// what only an index may say.
func TestFactsCannotHoldAReservedKey(t *testing.T) {
	for _, key := range []string{"negotiated:trait:derivedFacts", "negotiated:trait:doesNotExist", "negotiated:x"} {
		facts := factsOf(use("sdk/resource@5", 0, "trait:actionAccess", key))
		report := contract.Check(facts, hostIndex(contract.Both))
		require.Equal(t, []string{"contract.facts-invalid error"}, rulesOf(report), key)
		require.True(t, report.Refused(), key)
		data, err := json.Marshal(facts)
		require.NoError(t, err)
		fromBytes := contract.CheckDocument(contract.Plugin{ID: "p", Version: "1"}, data, hostIndex(contract.Both))
		require.Equal(t, []string{"contract.facts-invalid error"}, rulesOf(fromBytes), key)
	}
}

// A marked trait that the build has is not a lost feature: a claim above the build's revision with every item present
// is an inflated claim and stays an error; the warning is for what the build lacks.
func TestAMarkedTraitTheBuildHasDoesNotExcuseAnInflatedClaim(t *testing.T) {
	index, err := contract.SDKIndex()
	require.NoError(t, err)
	report := contract.Check(factsOf(use("sdk/resource@5", 99, "trait:derivedFacts")), index)
	require.Equal(t, []string{"K003 error"}, rulesOf(report))
	require.True(t, report.Refused())
}

// The markers the checker reads are in the embedded index, beside the traits they mark, and only there for traits.
func TestTheEmbeddedIndexCarriesTheMarkers(t *testing.T) {
	index, err := contract.SDKIndex()
	require.NoError(t, err)
	var marked int
	for _, row := range index.Surfaces {
		keys := map[string]bool{}
		for _, it := range row.Items {
			keys[it.Key] = true
		}
		for key := range keys {
			target, isMarker := strings.CutPrefix(key, contract.NegotiatedKind+":")
			if !isMarker {
				continue
			}
			marked++
			require.True(t, keys[target], "%s marks %s, which %s lacks", key, target, row.ID)
			require.True(t, strings.HasPrefix(target, "trait:"), "only a trait is marked: %s", target)
		}
	}
	require.Positive(t, marked)
}

// embeddedDetail is a real detail item of a surface of this build, and the revision that introduced it.
func embeddedDetail(t *testing.T, id string) contract.Item {
	t.Helper()
	snapshot, err := contract.EmbeddedSnapshot(id)
	require.NoError(t, err)
	for _, it := range snapshot.Items {
		if contract.IsDetail(it.Key) && strings.HasPrefix(it.Key, "field:") && it.Since > 0 {
			return it
		}
	}
	require.FailNow(t, "no detail item introduced after the first revision in "+id)
	return contract.Item{}
}

// A detail item is looked up where it is held: in the snapshot of the build that the index describes. A field that is
// there passes with the revision it needs; one that is not is K004, whatever the plugin says it requires; and a row
// whose snapshot cannot be had is not guessed at: the finding says the item cannot be verified and the verdict is
// not a pass.
func TestDetailItemsAreResolvedAgainstTheSnapshots(t *testing.T) {
	index, err := contract.SDKIndex()
	require.NoError(t, err)
	detail := embeddedDetail(t, "sdk/resource@5")

	pass := contract.Check(factsOf(use("sdk/resource@5", detail.Since, detail.Key)), index)
	require.Equal(t, contract.VerifyPass, pass.Verdict, "%+v", pass.Findings)
	require.Empty(t, pass.Findings)

	for name, key := range map[string]string{
		"a field that was never there": "field:omniview.resource.v2.Nope.f=1:singular:string:json=f",
		"a property that was never":    "prop:nope.Obj.x:string",
		"a value that was never":       "value:omniview.resource.v2.Nope.A=0",
		"a field of another number":    strings.Replace(detail.Key, "=1:", "=999:", 1),
	} {
		report := contract.Check(factsOf(use("sdk/resource@5", 0, key)), index)
		require.Equal(t, []string{"K004 error"}, rulesOf(report), name)
		require.Equal(t, key, report.Findings[0].Item, name)
		require.True(t, report.Refused(), name)
	}
	// One that is there and one that is not: only the second is named.
	both := contract.Check(factsOf(use("sdk/resource@5", 0, detail.Key, "prop:nope.Obj.x:string")), index)
	require.Equal(t, []string{"K004 error"}, rulesOf(both))
	require.Equal(t, "prop:nope.Obj.x:string", both.Findings[0].Item)
}

// Where the index has no detail and no snapshot stands in for it, the item is unverifiable: its own finding, naming
// the surface and how many items, and a verdict that is unverified, never a pass and never a refusal; and a surface
// whose row holds everything it has (no detail items) simply lacks the item.
func TestDetailItemsThatCannotBeResolvedAreUnverifiable(t *testing.T) {
	detail := item("field:x.M.f=1:singular:string:json=f", 1)
	more := item("field:x.M.g=2:singular:string:json=g", 1)
	full := surfaceOf(hostRow, 2, detail, more, item(rpcA, 0))
	index := indexOf(rowOf(full))

	report := contract.Check(factsOf(use(hostRow, 1, rpcA, detail.Key, more.Key)), index)
	require.Equal(t, []string{"contract.detail-unverifiable info"}, rulesOf(report))
	require.Equal(t, contract.VerifyUnverified, report.Verdict)
	require.False(t, report.Refused())
	require.Equal(t, hostRow, report.Findings[0].Surface)
	require.Contains(t, report.Findings[0].Message, "2 items")
	require.Contains(t, report.Findings[0].Message, hostRow)
	validateAgainstSchema(t, report)

	// A refusal from another item still refuses; the unverifiable item is reported beside it.
	refused := contract.Check(factsOf(use(hostRow, 1, rpcGone, detail.Key)), index)
	require.Equal(t, []string{"K004 error", "contract.detail-unverifiable info"}, rulesOf(refused))
	require.Equal(t, contract.VerifyFail, refused.Verdict)

	// A row with every item (its digest is that of its own items) has no detail: the item is not there.
	complete := indexOf(surfaceOf(hostRow, 2, item(rpcA, 0)))
	missing := contract.Check(factsOf(use(hostRow, 1, detail.Key)), complete)
	require.Equal(t, []string{"K004 error"}, rulesOf(missing))

	// A row with no digest, which an older generator wrote, cannot be matched to any snapshot.
	undigestedRow := rowOf(full)
	undigestedRow.Digest = ""
	old := contract.Check(factsOf(use(hostRow, 1, detail.Key)), indexOf(undigestedRow))
	require.Equal(t, contract.VerifyUnverified, old.Verdict)

	// The embedded snapshot of a surface is used only for the build it belongs to: a row with the same id and
	// another digest or revision is another build.
	index5, err := contract.SDKIndex()
	require.NoError(t, err)
	real5 := detailRow(t, index5, "sdk/resource@5")
	other := real5
	other.Digest = "sha256:" + strings.Repeat("ab", 32)
	elsewhere := contract.Check(factsOf(use("sdk/resource@5", 1, embeddedDetail(t, "sdk/resource@5").Key)), indexOf(other))
	require.Equal(t, contract.VerifyUnverified, elsewhere.Verdict, "%+v", elsewhere.Findings)
	later := real5
	later.Revision++
	require.Equal(t, contract.VerifyUnverified,
		contract.Check(factsOf(use("sdk/resource@5", 1, embeddedDetail(t, "sdk/resource@5").Key)), indexOf(later)).Verdict)
}

func detailRow(t *testing.T, index contract.Index, id string) contract.Snapshot {
	t.Helper()
	for _, row := range index.Surfaces {
		if row.ID == id {
			return row
		}
	}
	require.FailNow(t, "no row "+id)
	return contract.Snapshot{}
}

// The snapshot files of a folder resolve detail, read within the folder bound; a snapshot that is not the one the row
// describes, or cannot be read, or is not a regular file, is not used. (This drives the reader on an fs.FS; the public
// CheckWithSnapshots takes a directory path and reads it through an os.Root, see the unix test.)
func TestDetailFromAFolderOfSnapshots(t *testing.T) {
	detail := item("field:x.M.f=1:singular:string:json=f", 1)
	full := surfaceOf(hostRow, 2, detail, item(rpcA, 0))
	index := indexOf(rowOf(full))
	folder := func(s contract.Snapshot) fstest.MapFS {
		data, err := contract.MarshalSnapshot(s)
		require.NoError(t, err)
		return fstest.MapFS{contract.SnapshotFile(s.ID): {Data: data}}
	}

	pass := contract.CheckWithFolder(factsOf(use(hostRow, 1, rpcA, detail.Key)), index, folder(full))
	require.Equal(t, contract.VerifyPass, pass.Verdict, "%+v", pass.Findings)

	absent := contract.CheckWithFolder(factsOf(use(hostRow, 0, "prop:x.O.p:string")), index, folder(full))
	require.Equal(t, []string{"K004 error"}, rulesOf(absent))

	// Not the snapshot the row describes: another revision, another items, a file that is not there, one that is not
	// readable, and one that is not a regular file.
	otherRevision := surfaceOf(hostRow, 3, detail, item(rpcA, 0))
	otherItems := surfaceOf(hostRow, 2, item(rpcA, 0), item("rpc:x.S.Z:x.In->x.Out", 0))
	for name, files := range map[string]fstest.MapFS{
		"another revision": folder(otherRevision),
		"another items":    folder(otherItems),
		"no file":          {},
		"not readable":     {contract.SnapshotFile(hostRow): {Data: []byte("secret-token-123")}},
		"a link": {contract.SnapshotFile(hostRow): {
			Data: folder(full)[contract.SnapshotFile(hostRow)].Data, Mode: fs.ModeSymlink,
		}},
	} {
		report := contract.CheckWithFolder(factsOf(use(hostRow, 1, detail.Key)), index, files)
		require.Equal(t, contract.VerifyUnverified, report.Verdict, name)
		require.Equal(t, []string{"contract.detail-unverifiable info"}, rulesOf(report), name)
		data, err := contract.MarshalReport(report)
		require.NoError(t, err)
		require.NotContains(t, string(data), "secret-token-123", name)
	}
}
