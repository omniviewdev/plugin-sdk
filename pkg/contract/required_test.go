package contract_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// without is the document with one member removed, at a path of member names and list positions written as digits.
func without(t *testing.T, document map[string]any, path ...string) map[string]any {
	t.Helper()
	return edit(t, document, path, func(parent map[string]any, name string) { delete(parent, name) })
}

// nulled is the document with one member set to null.
func nulled(t *testing.T, document map[string]any, path ...string) map[string]any {
	t.Helper()
	return edit(t, document, path, func(parent map[string]any, name string) { parent[name] = nil })
}

func edit(t *testing.T, document map[string]any, path []string, apply func(map[string]any, string)) map[string]any {
	t.Helper()
	data, err := json.Marshal(document)
	require.NoError(t, err)
	var copied map[string]any
	require.NoError(t, json.Unmarshal(data, &copied))
	var node any = copied
	for _, step := range path[:len(path)-1] {
		switch typed := node.(type) {
		case map[string]any:
			node = typed[step]
		case []any:
			node = typed[0]
		}
	}
	apply(node.(map[string]any), path[len(path)-1]) //nolint:errcheck,forcetypeassert // a test document
	return copied
}

func marshal(t *testing.T, document map[string]any) []byte {
	t.Helper()
	data, err := json.Marshal(document)
	require.NoError(t, err)
	return data
}

func snapshotDocument() map[string]any {
	return map[string]any{
		"id": "sdk/a@1", "native": "Native", "revision": 1, "kind": []any{"proto"}, "direction": "both",
		"digest": contract.ItemsDigest([]contract.Item{{Key: "rpc:x.S.A:i->o", Since: 0}}),
		"items":  []any{map[string]any{"key": "rpc:x.S.A:i->o", "since": 0}},
	}
}

func indexDocument() map[string]any {
	return map[string]any{
		"format": contract.IndexFormat, "build": map[string]any{"owner": "sdk", "version": "dev", "commit": "abcdef1"},
		"surfaces": []any{snapshotDocument()},
	}
}

// A member that the format requires is there, and is not null: an omitted since would be since 0, and an omitted list
// would be an empty one, so a document that leaves one out would say something it does not. A member that is optional
// may be left out and may not be null either.
func TestTheReaderRequiresEveryRequiredMember(t *testing.T) {
	_, parseErr := contract.ParseSnapshot(marshal(t, snapshotDocument()))
	require.NoError(t, parseErr)
	_, parseErr = contract.ParseIndex(marshal(t, indexDocument()))
	require.NoError(t, parseErr)

	type paths = [][]string
	snapshotRequired := paths{
		{"id"}, {"native"}, {"revision"}, {"kind"}, {"direction"}, {"items"}, {"items", "0", "key"}, {"items", "0", "since"},
	}
	for _, path := range snapshotRequired {
		name := strings.Join(path, ".")
		t.Run("snapshot without "+name, func(t *testing.T) {
			_, err := contract.ParseSnapshot(marshal(t, without(t, snapshotDocument(), path...)))
			require.ErrorIs(t, err, contract.ErrUnreadable)
		})
		t.Run("snapshot with null "+name, func(t *testing.T) {
			_, err := contract.ParseSnapshot(marshal(t, nulled(t, snapshotDocument(), path...)))
			require.ErrorIs(t, err, contract.ErrUnreadable)
		})
	}
	indexRequired := paths{
		{"format"}, {"build"}, {"build", "owner"}, {"build", "version"}, {"surfaces"},
		{"surfaces", "0", "id"}, {"surfaces", "0", "native"}, {"surfaces", "0", "revision"}, {"surfaces", "0", "kind"},
		{"surfaces", "0", "direction"}, {"surfaces", "0", "items"}, {"surfaces", "0", "items", "0", "key"},
		{"surfaces", "0", "items", "0", "since"},
	}
	for _, path := range indexRequired {
		name := strings.Join(path, ".")
		t.Run("index without "+name, func(t *testing.T) {
			_, err := contract.ParseIndex(marshal(t, without(t, indexDocument(), path...)))
			require.ErrorIs(t, err, contract.ErrUnreadable)
		})
		t.Run("index with null "+name, func(t *testing.T) {
			_, err := contract.ParseIndex(marshal(t, nulled(t, indexDocument(), path...)))
			require.ErrorIs(t, err, contract.ErrUnreadable)
		})
	}

	// The optional members: left out is fine, null is not.
	_, parseErr = contract.ParseSnapshot(marshal(t, without(t, snapshotDocument(), "digest")))
	require.NoError(t, parseErr)
	_, parseErr = contract.ParseIndex(marshal(t, without(t, indexDocument(), "build", "commit")))
	require.NoError(t, parseErr)
	_, parseErr = contract.ParseSnapshot(marshal(t, nulled(t, snapshotDocument(), "digest")))
	require.ErrorIs(t, parseErr, contract.ErrUnreadable)
	_, parseErr = contract.ParseIndex(marshal(t, nulled(t, indexDocument(), "build", "commit")))
	require.ErrorIs(t, parseErr, contract.ErrUnreadable)

	// An empty list is a value: it is there.
	empty := snapshotDocument()
	empty["items"] = []any{}
	delete(empty, "digest")
	_, parseErr = contract.ParseSnapshot(marshal(t, empty))
	require.NoError(t, parseErr)
	index := indexDocument()
	index["surfaces"] = []any{}
	_, parseErr = contract.ParseIndex(marshal(t, index))
	require.NoError(t, parseErr)
}

// The comparison of two documents refuses what the reader refuses, with a message that holds none of it.
func TestComparingDocumentsThatLackARequiredMember(t *testing.T) {
	good := marshal(t, indexDocument())
	for _, bad := range [][]byte{
		marshal(t, without(t, indexDocument(), "surfaces")),
		marshal(t, without(t, indexDocument(), "surfaces", "0", "items", "0", "since")),
	} {
		for _, report := range []contract.Report{contract.CompareDocuments(good, bad), contract.CompareDocuments(bad, good)} {
			require.Equal(t, contract.VerdictUnreadable, report.Verdict())
			require.ErrorIs(t, report.Err, contract.ErrUnreadable)
		}
	}
}
