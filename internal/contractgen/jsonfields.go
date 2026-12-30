package contractgen

import (
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	"github.com/omniviewdev/plugin-sdk/internal/jsonshape"
	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/activity"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"

	_ "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin" // Declares the private wire types that the table names.
)

// JSONField says what one proto field that carries JSON holds. The field is a bytes (or string) field, and the JSON
// inside it is the wire of the surface that owns its message, so the Go types it holds are items of that surface.
type JSONField struct {
	// Field is the full name of the proto field.
	Field string
	// Roots are the Go types the field holds. A field that holds a list names the element type.
	Roots []reflect.Type
	// Wires are the types the field holds that are private to the package that encodes them, by the name they were
	// declared under with jsonshape.DeclareWire.
	Wires []string
	// Free is the reason the field holds a document with no members of its own, such as a JSON Schema, when it holds
	// no Roots.
	Free string
	// Gaps say, one reason each, what the field also holds that Roots do not name.
	Gaps []string
	// Codec are the packages, from the module root, whose code encodes or decodes the field. The binding check reads
	// them: each root must appear where the field is handled.
	Codec []string
}

const (
	codecResource = "pkg/resource/v2"
	codecPlugin   = "pkg/resource/v2/plugin"
	codecActivity = "pkg/activity"
)

// jsonFields are the proto fields that carry JSON, with what they hold. Every field of the descriptors named *_json,
// and each of jsonFieldExtras, must be here, and every entry must name such a field: TestEveryJSONFieldIsMapped.
//
//nolint:gochecknoglobals // A table, read-only.
var jsonFields = []JSONField{
	{
		Field: "omniview.resource.v2.ConnectionOutput.connection_json",
		Roots: []reflect.Type{reflect.TypeFor[types.Connection]()}, Codec: []string{codecPlugin},
	},
	{
		Field: "omniview.resource.v2.ConnectionOutput.status_json",
		Roots: []reflect.Type{reflect.TypeFor[types.ConnectionStatus]()}, Codec: []string{codecPlugin},
	},
	{
		Field: "omniview.resource.v2.ActionInput.expected_descriptor_json",
		Roots: []reflect.Type{reflect.TypeFor[action.Descriptor]()}, Codec: []string{codecResource},
	},
	{
		Field: "omniview.resource.v2.RelationshipDescriptor.extractor_json",
		Roots: []reflect.Type{reflect.TypeFor[resourcev2.RelationshipExtractor]()}, Codec: []string{codecResource},
	},
	{
		Field: "omniview.resource.v2.ActionStreamEvent.activity_json",
		Roots: []reflect.Type{reflect.TypeFor[resourcev2.ActivityPresentation]()}, Codec: []string{codecPlugin},
	},
	{
		Field: "omniview.resource.v2.ActionStreamEvent.affected_json",
		Roots: []reflect.Type{reflect.TypeFor[action.AffectedFrame]()}, Codec: []string{codecPlugin},
	},
	{
		Field: "omniview.resource.v2.Response.preview_json",
		Roots: []reflect.Type{reflect.TypeFor[action.Preview]()}, Codec: []string{codecPlugin},
	},
	{
		Field: "omniview.resource.v2.ConnectionStreamEvent.connections_json",
		Roots: []reflect.Type{
			reflect.TypeFor[types.Connection](), reflect.TypeFor[resourcev2.ConnectionMetadataEvent](),
		},
		Codec: []string{codecPlugin},
	},
	{
		Field: "omniview.resource.v2.AncillaryRequest.connection_json",
		Roots: []reflect.Type{reflect.TypeFor[types.Connection]()},
		Wires: []string{"pkg/resource/v2/plugin.connectionOverlayWire"},
		Codec: []string{codecPlugin},
	},
	{
		Field: "omniview.resource.v2.AncillaryRequest.access_json",
		Roots: []reflect.Type{reflect.TypeFor[resourcev2.ActionAccessRequest]()}, Codec: []string{codecPlugin, codecResource},
	},
	{
		Field: "omniview.resource.v2.AncillaryResponse.json",
		Roots: []reflect.Type{
			reflect.TypeFor[action.Descriptor](), reflect.TypeFor[resourcev2.ActionAccess](),
			reflect.TypeFor[resourcev2.ResourceDefinition](), reflect.TypeFor[resourcev2.ResourceGroup](),
			reflect.TypeFor[types.Connection](), reflect.TypeFor[resourcev2.ConnectionMetadataSnapshot](),
		},
		Codec: []string{codecPlugin, codecResource},
	},
	{
		Field: "omniview.resource.v2.NativeQueryDescriptor.input_schema_json",
		Free:  "a JSON Schema document that the plugin writes for its own query; the SDK reads it as a document",
	},
	{
		Field: "omniview.resource.v2.WriteDeclaration.consent_json",
		Roots: []reflect.Type{reflect.TypeFor[resourcev2.CreateFacts]()}, Codec: []string{codecResource},
	},
	{
		Field: "omniview.resource.v2.WriteDeclaration.hints_json",
		Free:  "what a later version says beside the consent of a verb; this one writes none, and a host ignores it",
	},
	{
		Field: "omniview.resource.v2.RunReport.report_json",
		Roots: []reflect.Type{
			reflect.TypeFor[resourcev2.RunStatus](), reflect.TypeFor[resourcev2.RunEnd](),
			reflect.TypeFor[resourcev2.CannotReport](),
		},
		Gaps:  []string{"the member says, which names the one of the three that the document is"},
		Codec: []string{codecResource},
	},
	{
		Field: "omniview.activity.v1.ReportRequest.payload",
		Roots: []reflect.Type{
			reflect.TypeFor[activity.BeginTaskRequest](), reflect.TypeFor[activity.Spec](),
			reflect.TypeFor[activity.ReportTaskRequest](), reflect.TypeFor[activity.FinishTaskRequest](),
			reflect.TypeFor[activity.AlertRequest](), reflect.TypeFor[activity.ResolveAlertRequest](),
		},
		Codec: []string{codecActivity},
	},
	{
		// The reply is the record with what SDK v0.34 does not know left out, so it is its own wire type.
		Field: "omniview.activity.v1.ReportResponse.record",
		Wires: []string{"pkg/activity.replyRecord"},
		Codec: []string{codecActivity},
	},
}

// jsonFieldExtras are the fields that carry JSON and are not named *_json, each with the reason it is one.
//
//nolint:gochecknoglobals // A table, read-only.
var jsonFieldExtras = map[string]string{
	"omniview.resource.v2.AncillaryResponse.json": "the answer of an ancillary call: a JSON document, named json",
	"omniview.activity.v1.ReportRequest.payload":  "the request of an activity operation, encoded as JSON in bytes",
	"omniview.activity.v1.ReportResponse.record":  "the record that answers an activity report, encoded as JSON in bytes",
}

// JSONFields returns what each proto field that carries JSON holds. The result is a copy.
func JSONFields() []JSONField { return slices.Clone(jsonFields) }

// FieldRoots are the Go types that a field holds: its Roots, and the private wire types it names. A wire that no
// package declared is an error.
func (f JSONField) FieldRoots() ([]reflect.Type, error) {
	roots := slices.Clone(f.Roots)
	for _, name := range f.Wires {
		wire, declared := jsonshape.Wire(name)
		if !declared {
			return nil, fmt.Errorf("%s names the wire %s, which no package declared", f.Field, name)
		}
		roots = append(roots, wire)
	}
	return roots, nil
}

// JSONFieldItems are the items of what one field holds, as the snapshot of its surface has them.
func JSONFieldItems(field string) ([]string, error) {
	for _, entry := range jsonFields {
		if entry.Field != field {
			continue
		}
		roots, err := entry.FieldRoots()
		if err != nil {
			return nil, err
		}
		wire := make([]WireJSONRoot, len(roots))
		for i, root := range roots {
			wire[i] = WireJSONRoot{Type: root}
		}
		return WireJSONItems(wire)
	}
	return nil, fmt.Errorf("%s is not in the table of JSON fields", field)
}

// JSONFieldNames are the full names of the proto fields that carry JSON, read from the descriptors: every bytes or
// string field of a file of the SDK that is named *_json, and the fields of jsonFieldExtras that exist.
func JSONFieldNames() []string {
	var names []string
	protoregistry.GlobalFiles.RangeFiles(func(file protoreflect.FileDescriptor) bool {
		if strings.HasPrefix(file.Path(), protoSDKPrefix) {
			names = appendJSONFields(names, file.Messages())
		}
		return true
	})
	for name := range jsonFieldExtras {
		if _, err := protoregistry.GlobalFiles.FindDescriptorByName(protoreflect.FullName(name)); err == nil {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return slices.Compact(names)
}

func appendJSONFields(names []string, messages protoreflect.MessageDescriptors) []string {
	for i := range messages.Len() {
		message := messages.Get(i)
		for j := range message.Fields().Len() {
			field := message.Fields().Get(j)
			carrier := field.Kind() == protoreflect.BytesKind || field.Kind() == protoreflect.StringKind
			if carrier && strings.HasSuffix(string(field.Name()), "_json") {
				names = append(names, string(field.FullName()))
			}
		}
		names = appendJSONFields(names, message.Messages())
	}
	return names
}

// CheckJSONFields compares the fields that carry JSON with a table of what they hold: a field with no entry, an entry
// for a field that does not exist or is not bytes or string, an entry that holds nothing and says no reason, and an
// entry for the same field twice are each an error that names the field.
func CheckJSONFields(names []string, table []JSONField) error {
	mapped := map[string]bool{}
	var problems []string
	for _, entry := range table {
		switch {
		case mapped[entry.Field]:
			problems = append(problems, entry.Field+" is mapped twice")
		case len(entry.Roots) == 0 && len(entry.Wires) == 0 && entry.Free == "":
			problems = append(problems, entry.Field+" holds no root type and gives no reason")
		case len(entry.Roots)+len(entry.Wires) > 0 && entry.Free != "":
			problems = append(problems, entry.Field+" holds root types and is also free-form")
		}
		mapped[entry.Field] = true
		if !slices.Contains(names, entry.Field) {
			problems = append(problems, entry.Field+" is mapped and is not a field that carries JSON")
		}
	}
	for _, name := range names {
		if !mapped[name] {
			problems = append(problems, name+" carries JSON and holds no mapped type: add it to jsonFields")
		}
	}
	if len(problems) > 0 {
		return fmt.Errorf("%s", strings.Join(problems, "; "))
	}
	return nil
}
