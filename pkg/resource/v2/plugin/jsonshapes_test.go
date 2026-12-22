//nolint:testpackage // The test calls the package's unexported encoder and names its unexported wire types.
package plugin

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/jsonshape"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// The overlay request is checked against what the real encoder writes for it: the optional private credentials of an
// upsert are in some encodings and not in others (omitted inherits, an explicit empty map clears), and a member that
// the encoder writes and the declaration does not have is found.
func TestTheOverlayWireIsWhatTheEncoderWrites(t *testing.T) {
	plain := types.Connection{ID: "one", Name: "One"}
	withSecret := types.Connection{ID: "two", Name: "Two"}
	withSecret.SetSensitiveData(map[string]any{"password": "p"})
	cleared := types.Connection{ID: "three", Name: "Three"}
	cleared.SetSensitiveData(map[string]any{})

	var encodings [][]byte
	for _, overlay := range []resourcev2.ConnectionOverlay{
		{},
		{Upserts: []types.Connection{plain, withSecret, cleared}, DisabledIDs: []string{"four"}},
	} {
		body, err := encodeConnectionOverlay(overlay)
		require.NoError(t, err)
		encodings = append(encodings, body)
	}
	wire, declared := jsonshape.Wire("pkg/resource/v2/plugin.connectionOverlayWire")
	require.True(t, declared)
	require.Equal(t, reflect.TypeFor[connectionOverlayWire](), wire)
	shape, _ := jsonshape.Lookup(wire)
	require.NoError(t, jsonshape.Check(shape, encodings...))

	// The members of each upsert were checked with the wire (nested, so a member the connection lacks is not an
	// error); the private credentials are some upserts' and not others', and the shape says so.
	var decoded struct {
		Upserts []map[string]json.RawMessage `json:"upserts"`
	}
	require.NoError(t, json.Unmarshal(encodings[1], &decoded))
	var carrying int
	for _, upsert := range decoded.Upserts {
		if _, has := upsert["sensitiveData"]; has {
			carrying++
		}
	}
	require.Equal(t, 2, carrying, "omitted inherits; present, even empty, replaces")
	upsertShape, ok := jsonshape.Lookup(reflect.TypeFor[connectionOverlayUpsert]())
	require.True(t, ok)
	var names []string
	for _, member := range upsertShape.Members {
		names = append(names, member.Name)
	}
	require.Contains(t, names, "sensitiveData", "the private credentials are a member of the request")
	require.Contains(t, string(encodings[1]), `"sensitiveData":{}`, "an explicit empty map is written, and clears")
}
