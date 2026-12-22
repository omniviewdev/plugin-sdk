package action

import (
	"reflect"

	"github.com/omniviewdev/plugin-sdk/internal/jsonshape"
)

// The names of the members that more than one declaration spells.
const (
	memberType        = "type"
	memberProperties  = "properties"
	memberRequired    = "required"
	memberDescription = "description"
	memberAdditional  = "additionalProperties"
	memberMinimum     = "minimum"
)

// The types of this package that write their own JSON, and the members each writes. The contract generator reads
// these, not the struct tags, and jsonshapes_test.go checks each against what the encoders really write.
//
//nolint:gochecknoinits // A declaration, next to the encoders it describes, read by the contract generator.
func init() {
	str, boolean := reflect.TypeFor[string](), reflect.TypeFor[bool]()
	strings := reflect.TypeFor[[]string]()
	properties := reflect.TypeFor[map[string]SchemaProperty]()

	// A preview always writes its three lists; a change leaves out an empty before or after.
	jsonshape.Declare(reflect.TypeFor[Preview](), jsonshape.Shape{Members: []jsonshape.Member{
		{Name: "changes", Of: reflect.TypeFor[[]Change]()},
		{Name: "warnings", Of: strings},
		{Name: "blockers", Of: strings},
	}})
	// A frame always writes its sequence, its resources (an empty list is []) and the final mark.
	jsonshape.Declare(reflect.TypeFor[AffectedFrame](), jsonshape.Shape{Members: []jsonshape.Member{
		{Name: "sequence", Of: reflect.TypeFor[uint32]()},
		{Name: "resources", Of: reflect.TypeFor[[]AffectedResource]()},
		{Name: "final", Of: boolean},
	}})
	// A scalar writes its kind, and a value for every kind but null.
	jsonshape.Declare(reflect.TypeFor[Scalar](), jsonshape.Shape{Members: []jsonshape.Member{
		{Name: "kind", Of: str},
		{Name: "value", Optional: true},
	}})
	// A schema is an object root: it always writes its type.
	jsonshape.Declare(reflect.TypeFor[Schema](), jsonshape.Shape{Members: []jsonshape.Member{
		{Name: memberType, Of: str},
		{Name: memberProperties, Of: properties, Optional: true},
		{Name: memberRequired, Of: strings, Optional: true},
		{Name: memberDescription, Of: str, Optional: true},
		{Name: memberAdditional, Of: boolean, Optional: true},
	}})
	jsonshape.Declare(reflect.TypeFor[SchemaProperty](), jsonshape.Shape{Members: []jsonshape.Member{
		{Name: memberType, Of: str},
		{Name: memberDescription, Of: str, Optional: true},
		{Name: "enum", Of: strings, Optional: true},
		{Name: memberMinimum, Of: reflect.TypeFor[float64](), Optional: true},
		{Name: "maximum", Of: reflect.TypeFor[float64](), Optional: true},
		{Name: "minLength", Of: reflect.TypeFor[uint64](), Optional: true},
		{Name: memberProperties, Of: properties, Optional: true},
		{Name: memberRequired, Of: strings, Optional: true},
		{Name: memberAdditional, Of: boolean, Optional: true},
		{Name: "items", Of: reflect.TypeFor[SchemaProperty](), Optional: true},
	}})
}
