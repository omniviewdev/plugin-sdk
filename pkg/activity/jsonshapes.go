package activity

import (
	"reflect"

	"github.com/omniviewdev/plugin-sdk/internal/jsonshape"
)

// The record a plugin is told is a type of this package that is not exported. It is declared by name, so that the
// contract generator reaches it, and its members are its struct tags, as the server writes it with encoding/json.
//
//nolint:gochecknoinits // A declaration, next to the encoder it describes, read by the contract generator.
func init() {
	jsonshape.DeclareWire("pkg/activity.replyRecord", reflect.TypeFor[replyRecord](),
		jsonshape.Tags(reflect.TypeFor[replyRecord]()))
}
