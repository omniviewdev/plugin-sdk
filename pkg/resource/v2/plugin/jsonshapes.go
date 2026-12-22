package plugin

import (
	"reflect"

	"github.com/omniviewdev/plugin-sdk/internal/jsonshape"
)

// The request that applies a connection overlay is written with types that are private to this package. They are
// declared by name, so that the contract generator reaches them: the body is the upserts, each a connection with its
// private credentials beside it when it has them, and the ids that the host disabled.
//
//nolint:gochecknoinits // A declaration, next to the encoder it describes, read by the contract generator.
func init() {
	jsonshape.DeclareTags(reflect.TypeFor[connectionOverlayUpsert]())
	jsonshape.DeclareWire("pkg/resource/v2/plugin.connectionOverlayWire", reflect.TypeFor[connectionOverlayWire](),
		jsonshape.Tags(reflect.TypeFor[connectionOverlayWire]()))
}
