package resourcev2

import (
	"reflect"
	"time"

	"github.com/omniviewdev/plugin-sdk/internal/jsonshape"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

// The types of this package that write their own JSON, and the members each writes. The contract generator reads
// these, not the struct tags, and jsonshapes_test.go checks each against what the encoders really write.
//
//nolint:gochecknoinits // A declaration, next to the encoders it describes, read by the contract generator.
func init() {
	const memberValue = "value"
	str := reflect.TypeFor[string]()

	// These encoders validate or canonicalize a copy of the same struct and write its tags.
	jsonshape.DeclareTags(reflect.TypeFor[ResourceAddress]())
	jsonshape.DeclareTags(reflect.TypeFor[ScopeConstraint]())
	// A scope is the list of its constraints, sorted by dimension.
	jsonshape.Declare(reflect.TypeFor[QueryScope](), jsonshape.Shape{
		Value: "array", Elem: reflect.TypeFor[ScopeConstraint](),
	})

	// A current or stale entry writes its value, null included; an unavailable one writes its state and its error
	// and neither value nor observation time.
	metadata := []jsonshape.Member{
		{Name: "state", Of: str},
		{Name: memberValue, Optional: true},
		{Name: "observedAt", Of: reflect.TypeFor[time.Time](), Optional: true},
		{Name: "error", Of: reflect.TypeFor[ConnectionMetadataError](), Optional: true},
	}
	jsonshape.Declare(reflect.TypeFor[ConnectionMetadataEntry](), jsonshape.Shape{Members: metadata})
	jsonshape.Declare(reflect.TypeFor[ConnectionMetadataObservation](), jsonshape.Shape{Members: metadata})

	// The body of an access request is EncodeActionAccessRequest's, not the struct's: the route travels beside it,
	// and the members are named in lower case.
	jsonshape.Declare(reflect.TypeFor[ActionAccessRequest](), jsonshape.Shape{Members: []jsonshape.Member{
		{Name: "reference", Of: reflect.TypeFor[ResourceReference](), Optional: true},
		{Name: "typeTarget", Of: reflect.TypeFor[TypeActionTarget](), Optional: true},
		{Name: "actions", Of: reflect.TypeFor[[]string]()},
	}})

	// A tagged value writes its kind, and a value for every kind but null.
	jsonshape.Declare(reflect.TypeFor[Value](), jsonshape.Shape{Members: []jsonshape.Member{
		{Name: "kind", Of: str},
		{Name: memberValue, Optional: true},
	}})

	// A request writes the route and reference its scope needs, and always its action and input.
	jsonshape.Declare(reflect.TypeFor[ActionRequest](), jsonshape.Shape{Members: []jsonshape.Member{
		{Name: "route", Of: reflect.TypeFor[AccessRoute](), Optional: true},
		{Name: "reference", Of: reflect.TypeFor[ResourceReference](), Optional: true},
		{Name: "typeTarget", Of: reflect.TypeFor[TypeActionTarget](), Optional: true},
		{Name: "action", Of: str},
		{Name: "input", Of: reflect.TypeFor[Value]()},
		{Name: "expectedDescriptor", Of: reflect.TypeFor[sdkaction.Descriptor](), Optional: true},
		{Name: "operationId", Of: str, Optional: true},
	}})
}
