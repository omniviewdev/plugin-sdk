//nolint:testpackage // The tests build values with the package's own unexported fixtures.
package resourcev2

import (
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/internal/jsonshape"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

// Each declared shape is checked against what the type's own encoder writes: every declared member is in some encoding,
// a member that is not optional is in all of them, and no encoding has a member that is not declared. The cases that
// drop members are the ones the struct tags would have got wrong.
func TestDeclaredJSONShapesAreWhatTheEncodersWrite(t *testing.T) {
	t.Run("ResourceAddress", func(t *testing.T) {
		require.NoError(t, jsonshape.Verify[ResourceAddress](
			`{"provider":"p","authority":"a","type":"t","scope":[],"id":"id"}`,
			`{"provider":"p","authority":"a","type":"t","scope":[{"dimension":"ns","value":"x"}],"id":"id"}`,
		))
	})
	t.Run("ScopeConstraint", func(t *testing.T) {
		require.NoError(t, jsonshape.Verify[ScopeConstraint](
			`{"dimension":"x","match":"any"}`, `{"dimension":"x","match":"oneOf","values":["a","b"]}`,
		))
	})
	t.Run("QueryScope", func(t *testing.T) {
		require.NoError(t, jsonshape.Verify[QueryScope](
			`[]`, `[{"dimension":"x","match":"any"},{"dimension":"a","match":"oneOf","values":["a"]}]`,
		))
	})
	t.Run("Value", func(t *testing.T) {
		require.NoError(t, jsonshape.Verify[Value](
			`{"kind":"null"}`, `{"kind":"bool","value":false}`, `{"kind":"string","value":"x"}`,
			`{"kind":"int64","value":"-9"}`, `{"kind":"list","value":[{"kind":"null"}]}`,
		))
	})
	observedAt := time.Date(2024, 1, 2, 3, 4, 5, 0, time.UTC)
	failure := &ConnectionMetadataError{Code: "OBSERVATION_FAILED", Message: "Fact is unavailable."}
	t.Run("ConnectionMetadataEntry", func(t *testing.T) {
		require.NoError(t, jsonshape.VerifyValues(
			ConnectionMetadataEntry{State: "current", Value: false, ObservedAt: &observedAt},
			ConnectionMetadataEntry{State: "stale", Value: nil, ObservedAt: &observedAt},
			ConnectionMetadataEntry{State: "unavailable", Error: failure},
		))
	})
	t.Run("ConnectionMetadataObservation", func(t *testing.T) {
		require.NoError(t, jsonshape.VerifyValues(
			ConnectionMetadataObservation{State: "success", Value: "x", ObservedAt: observedAt},
			ConnectionMetadataObservation{State: "unavailable", Error: failure},
		))
	})
	t.Run("ActionAccessRequest", func(t *testing.T) {
		route := AccessRoute{Connection: "c"}
		requests := []ActionAccessRequest{
			{Route: route, Reference: instanceActionRequest("").Reference, Actions: []string{"run"}},
			{Route: route, Actions: []string{"run"}},
			{
				Route: route, Actions: []string{"run"},
				TypeTarget: &TypeActionTarget{Provider: "p", Authority: "a", Type: "t", Scope: QueryScope{}},
			},
		}
		var encodings [][]byte
		for _, request := range requests {
			body, err := EncodeActionAccessRequest(request)
			require.NoError(t, err)
			encodings = append(encodings, body)
		}
		shape, declared := jsonshape.Lookup(reflect.TypeFor[ActionAccessRequest]())
		require.True(t, declared)
		require.NoError(t, jsonshape.Check(shape, encodings...))
	})
	t.Run("ActionRequest", func(t *testing.T) {
		instance := instanceActionRequest("op-1")
		pinned := instanceActionRequest("")
		pinned.ExpectedDescriptor = &sdkaction.Descriptor{
			ID: "run", Label: "Run", Description: "Run the operation.", Icon: "play",
			Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
		}
		connection := ActionRequest{Route: AccessRoute{Connection: "c"}, Action: "run", Input: Value{Kind: "null"}}
		plugin := ActionRequest{Action: "run", Input: Value{Kind: "null"}}
		typed := ActionRequest{
			Route: AccessRoute{Connection: "c"}, Action: "run", Input: Value{Kind: "null"},
			TypeTarget: &TypeActionTarget{Provider: "p", Authority: "a", Type: "t", Scope: QueryScope{}},
		}
		require.NoError(t, jsonshape.VerifyValues(instance, pinned, connection, plugin, typed))
	})
}
