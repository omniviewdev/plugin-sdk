package contractgen

import (
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	// The generated packages register their descriptors, the one source of the proto items. A package that is not
	// imported here is a file that TestEveryProtoDeclarationHasOneOwner cannot see, so each is imported.
	_ "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	_ "github.com/omniviewdev/plugin-sdk/proto/v1/activity"
	_ "github.com/omniviewdev/plugin-sdk/proto/v1/common"
	_ "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
	_ "github.com/omniviewdev/plugin-sdk/proto/v1/exec"
	_ "github.com/omniviewdev/plugin-sdk/proto/v1/hostconnections"
	_ "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
	_ "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
	_ "github.com/omniviewdev/plugin-sdk/proto/v1/logs"
	_ "github.com/omniviewdev/plugin-sdk/proto/v1/metric"
	_ "github.com/omniviewdev/plugin-sdk/proto/v1/networker"
	_ "github.com/omniviewdev/plugin-sdk/proto/v1/settings"
	_ "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
	_ "github.com/omniviewdev/plugin-sdk/proto/v2/logs"
)

// protoFileOwners says which surface owns each descriptor file, by the Native of its row: every message, enum and
// method of the file is the surface's, except the ones protoCarves takes out. The file paths are the ones the
// generated packages register. A registered file of the SDK that is not here fails
// TestEveryProtoDeclarationHasOneOwner.
//
//nolint:gochecknoglobals // A table, read-only.
var protoFileOwners = map[string]string{
	"proto/v1/lifecycle/lifecycle.proto":              "PluginInfoMajor",
	"proto/resource/v2/domain.proto":                  nativeResource,
	"proto/resource/v2/ancillary.proto":               nativeResource,
	"proto/resource/v2/source.proto":                  nativeResource,
	"proto/v1/common/common.proto":                    nativeResource,
	"proto/v1/hostconnections/host_connections.proto": "HostConnectionsWire",
	"proto/v1/exec/exec.proto":                        "ExecSessionWire",
	"proto/v1/logs/logs.proto":                        "LogsV1Major",
	"proto/v1/metric/metric.proto":                    "MetricSessionWire",
	"proto/v1/networker/networker.proto":              "NetworkerSessionWire",
	"proto/v1/credential/credential.proto":            nativeCredential,
	"proto/v1/credential/binding.proto":               nativeCredential,
	"proto/v1/credential/host.proto":                  nativeCredential,
	"proto/v1/activity/activity.proto":                "ActivityWire",
	"proto/v1/hostgraph/host_graph.proto":             "HostGraphWire",
	"proto/v1/signals/signals.proto":                  "SignalsFrameMajor",
	"proto/v1/signals/frame.proto":                    "SignalsFrameMajor",
	"proto/v2/logs/logs.proto":                        "LogsV2Major",
	"proto/v1/settings/settings.proto":                "SettingsMajor",
}

// protoCarves are the declarations that a surface takes out of a file that another surface owns, by the Native of the
// surface that takes them: a top-level message or enum by its full name, a method as <service>.<method> by its full
// name. A file that two wire versions ride on is split here, so that removing a field of one surface's message is a
// change of that surface only. A message that both use is owned by the one that declares it, and the other holds a
// uses item for it.
//
//nolint:gochecknoglobals // A table, read-only.
var protoCarves = map[string][]string{
	// Diagnostics is the GetDiagnostics call and the payload it carries; plugin identification keeps the rest of the
	// lifecycle service.
	"DiagnosticsSchema": {
		"omniview.sdk.lifecycle.v1.PluginLifecycle.GetDiagnostics",
		"omniview.sdk.lifecycle.v1.GetDiagnosticsRequest", "omniview.sdk.lifecycle.v1.GetDiagnosticsResponse",
		"omniview.sdk.lifecycle.v1.DiagBuildInfo", "omniview.sdk.lifecycle.v1.DiagKind",
		"omniview.sdk.lifecycle.v1.DiagKey", "omniview.sdk.lifecycle.v1.DiagMetric",
		"omniview.sdk.lifecycle.v1.DiagPoint", "omniview.sdk.lifecycle.v1.DiagExemplar",
		"omniview.sdk.lifecycle.v1.DiagExpHistogram", "omniview.sdk.lifecycle.v1.DiagAttr",
	},
	// The resource-aware log session is one call and its answer; the log service keeps the rest of the file.
	"LogsSessionWire": {
		"omniview.sdk.logs.v1.LogPlugin.CreateResourceSession",
		"omniview.sdk.logs.v1.ResourceLogSessionResponse",
	},
	// The finite metrics are four calls and the types of their catalog, query and answer; the metric sessions keep
	// the rest of the file.
	nativeMetricFinite: {
		"omniview.sdk.metric.v1.MetricPlugin.GetFiniteCapabilities",
		"omniview.sdk.metric.v1.MetricPlugin.GetResourceMetricsCatalog",
		"omniview.sdk.metric.v1.MetricPlugin.QueryResources",
		"omniview.sdk.metric.v1.MetricPlugin.GetMetricOwnerCatalog",
		"omniview.sdk.metric.v1.MetricSourceRef", "omniview.sdk.metric.v1.FiniteMetricDescriptor",
		"omniview.sdk.metric.v1.MetricFieldBinding", "omniview.sdk.metric.v1.MetricDefinition",
		"omniview.sdk.metric.v1.MetricQueryContext", "omniview.sdk.metric.v1.ResourceMetricTarget",
		"omniview.sdk.metric.v1.ResourceMetricsQuery", "omniview.sdk.metric.v1.ResourceMetricPoint",
		"omniview.sdk.metric.v1.ResourceMetricResult", "omniview.sdk.metric.v1.ResourceMetricsResponse",
		"omniview.sdk.metric.v1.ResourceMetricsCatalog", "omniview.sdk.metric.v1.ResourceMetricsCatalogRequest",
		"omniview.sdk.metric.v1.FiniteMetricCapabilities", "omniview.sdk.metric.v1.MetricScopeField",
		"omniview.sdk.metric.v1.MetricOwnerCatalog",
	},
}

// protoSDKPrefix is the folder of the SDK's descriptor files.
const protoSDKPrefix = "proto/"

// ProtoOwners is the surface that owns each top-level message, enum and method of the SDK's descriptor files, by
// full name and by the Native of the surface. It is an error for a registered file of the SDK to have no owner, for a
// file of the table not to be registered, for a carved name to be no declaration or to be taken twice, and for a
// carve to name a declaration of a file that the same surface owns.
func ProtoOwners() (map[string]string, error) {
	declarations := map[string]string{} // full name → the default owner, the file's
	registered := map[string]bool{}
	var failure error
	protoregistry.GlobalFiles.RangeFiles(func(file protoreflect.FileDescriptor) bool {
		if !strings.HasPrefix(file.Path(), protoSDKPrefix) {
			return true
		}
		registered[file.Path()] = true
		owner, owned := protoFileOwners[file.Path()]
		if !owned {
			failure = fmt.Errorf("the descriptor file %s belongs to no surface: add it to protoFileOwners", file.Path())
			return false
		}
		forEachDeclaration(file, func(name protoreflect.FullName) { declarations[string(name)] = owner })
		return true
	})
	if failure != nil {
		return nil, failure
	}
	for name := range protoFileOwners {
		if !registered[name] {
			return nil, fmt.Errorf("protoFileOwners names %s, which is not a registered descriptor file", name)
		}
	}
	owners := maps.Clone(declarations)
	carved := map[string]bool{}
	for native, names := range protoCarves {
		for _, name := range names {
			switch owner, known := declarations[name]; {
			case !known:
				return nil, fmt.Errorf("protoCarves names %s, which is no declaration of a descriptor file", name)
			case carved[name]:
				return nil, fmt.Errorf("%s is carved out twice", name)
			case owner == native:
				return nil, fmt.Errorf("%s is carved out for %s, which owns its file", name, native)
			}
			carved[name] = true
			owners[name] = native
		}
	}
	return owners, nil
}

// forEachDeclaration calls visit with the full name of each top-level message, enum and method of a file.
func forEachDeclaration(file protoreflect.FileDescriptor, visit func(protoreflect.FullName)) {
	for i := range file.Messages().Len() {
		if message := file.Messages().Get(i); !message.IsMapEntry() {
			visit(message.FullName())
		}
	}
	for i := range file.Enums().Len() {
		visit(file.Enums().Get(i).FullName())
	}
	for i := range file.Services().Len() {
		for j := range file.Services().Get(i).Methods().Len() {
			visit(file.Services().Get(i).Methods().Get(j).FullName())
		}
	}
}

// ProtoSources are the proto surfaces' sources: each reads the registered descriptors for the declarations that its
// surface owns.
func ProtoSources() []Source {
	owners, err := ProtoOwners()
	natives := map[string]bool{}
	for _, native := range owners {
		natives[native] = true
	}
	var sources []Source
	for native := range natives {
		sources = append(sources, Source{Native: native, Items: func(fs.FS) ([]string, error) {
			if err != nil {
				return nil, err
			}
			var keys []string
			protoregistry.GlobalFiles.RangeFiles(func(file protoreflect.FileDescriptor) bool {
				if strings.HasPrefix(file.Path(), protoSDKPrefix) {
					keys = append(keys, ProtoItems(file, func(name protoreflect.FullName) bool {
						return owners[string(name)] == native
					})...)
				}
				return true
			})
			return keys, nil
		}})
	}
	slices.SortFunc(sources, func(a, b Source) int { return strings.Compare(a.Native, b.Native) })
	return sources
}

// ProtoFileItems is the items of one descriptor file that is one surface's, in no particular order. See ProtoItems.
func ProtoFileItems(file protoreflect.FileDescriptor) []string { return ProtoItems(file, nil) }

// ProtoItems is the items of the declarations of one descriptor file that owns says are the surface's, in no particular
// order; a nil owns is every declaration:
//
//	rpc:<service>.<method>:<input>-><output>              a * before a type marks a stream
//	message:<name>
//	field:<message>.<field>=<number>:<label>:<type>[:oneof=<name>]:json=<json name>[:packed]
//	enum:<name>
//	value:<enum>.<value>=<number>
//	reserved:<message or enum>:number=<n>[-<m>] | name=<name>
//	uses:<name>                                           a declaration of another surface that these refer to
//
// Names are full names. The label is singular, optional (explicit presence), repeated or map (its type is then
// map<key,value>), and the type is a scalar kind or the full name of a message or an enum. The number, the type, the
// label, the oneof, the JSON name (it is the member name of the JSON form) and the packing (it is the encoding of a
// repeated scalar) are in the key, so a change to any of them takes the old key away and is a removal. A map entry
// message is not an item, and the synthetic oneof of a proto3 optional field is not a oneof.
//
// What the keys do not state, on purpose: a field default (proto3 has none, and a proto2 file is not part of the SDK),
// and which file of a surface a declaration is in (moving a message between two files of the same package changes no
// wire).
func ProtoItems(file protoreflect.FileDescriptor, owns func(protoreflect.FullName) bool) []string {
	if owns == nil {
		owns = func(protoreflect.FullName) bool { return true }
	}
	items := protoWalk{owns: owns, uses: map[string]bool{}}
	services := file.Services()
	for i := range services.Len() {
		service := services.Get(i)
		for j := range service.Methods().Len() {
			if method := service.Methods().Get(j); owns(method.FullName()) {
				items.rpc(service, method)
			}
		}
	}
	for i := range file.Messages().Len() {
		if message := file.Messages().Get(i); !message.IsMapEntry() && owns(message.FullName()) {
			items.message(message)
		}
	}
	for i := range file.Enums().Len() {
		if enum := file.Enums().Get(i); owns(enum.FullName()) {
			items.enum(enum)
		}
	}
	for name := range items.uses {
		items.keys = append(items.keys, "uses:"+name)
	}
	return items.keys
}

type protoWalk struct {
	keys []string
	owns func(protoreflect.FullName) bool
	uses map[string]bool
}

func streamed(is bool) string {
	if is {
		return "*"
	}
	return ""
}

func (w *protoWalk) rpc(service protoreflect.ServiceDescriptor, method protoreflect.MethodDescriptor) {
	w.keys = append(w.keys, fmt.Sprintf("rpc:%s.%s:%s->%s", service.FullName(), method.Name(),
		streamed(method.IsStreamingClient())+string(method.Input().FullName()),
		streamed(method.IsStreamingServer())+string(method.Output().FullName())))
	w.refer(method.Input())
	w.refer(method.Output())
}

// refer notes a message or enum that is not this surface's, by its top-level declaration, unless it is a well-known
// type: it is a dependency of the surface and a uses item.
func (w *protoWalk) refer(declaration protoreflect.Descriptor) {
	top := declaration
	for top.Parent() != nil {
		if _, isFile := top.Parent().(protoreflect.FileDescriptor); isFile {
			break
		}
		top = top.Parent()
	}
	name := top.FullName()
	if strings.HasPrefix(top.ParentFile().Path(), "google/protobuf/") || w.owns(name) {
		return
	}
	w.uses[string(name)] = true
}

func (w *protoWalk) message(message protoreflect.MessageDescriptor) {
	w.keys = append(w.keys, "message:"+string(message.FullName()))
	fields := message.Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		w.keys = append(w.keys, fieldItem(field))
		switch {
		case field.IsMap():
			if value := field.MapValue(); value.Message() != nil || value.Enum() != nil {
				w.referField(value)
			}
		case field.Message() != nil || field.Enum() != nil:
			w.referField(field)
		}
	}
	for i := range message.ReservedRanges().Len() {
		bounds := message.ReservedRanges().Get(i)
		w.keys = append(w.keys, reservedNumbers(message.FullName(), int32(bounds[0]), int32(bounds[1])-1))
	}
	for i := range message.ReservedNames().Len() {
		w.keys = append(w.keys, fmt.Sprintf("reserved:%s:name=%s", message.FullName(), message.ReservedNames().Get(i)))
	}
	for i := range message.Messages().Len() {
		if nested := message.Messages().Get(i); !nested.IsMapEntry() {
			w.message(nested)
		}
	}
	for i := range message.Enums().Len() {
		w.enum(message.Enums().Get(i))
	}
}

func (w *protoWalk) referField(field protoreflect.FieldDescriptor) {
	if message := field.Message(); message != nil {
		w.refer(message)
		return
	}
	w.refer(field.Enum())
}

func (w *protoWalk) enum(enum protoreflect.EnumDescriptor) {
	w.keys = append(w.keys, "enum:"+string(enum.FullName()))
	for i := range enum.Values().Len() {
		value := enum.Values().Get(i)
		w.keys = append(w.keys, fmt.Sprintf("value:%s.%s=%d", enum.FullName(), value.Name(), value.Number()))
	}
	for i := range enum.ReservedRanges().Len() {
		bounds := enum.ReservedRanges().Get(i)
		w.keys = append(w.keys, reservedNumbers(enum.FullName(), int32(bounds[0]), int32(bounds[1])))
	}
	for i := range enum.ReservedNames().Len() {
		w.keys = append(w.keys, fmt.Sprintf("reserved:%s:name=%s", enum.FullName(), enum.ReservedNames().Get(i)))
	}
}

func fieldItem(field protoreflect.FieldDescriptor) string {
	label, kind := "singular", scalarOrName(field)
	switch {
	case field.IsMap():
		label = "map"
		kind = "map<" + scalarOrName(field.MapKey()) + "," + scalarOrName(field.MapValue()) + ">"
	case field.IsList():
		label = "repeated"
	case field.HasOptionalKeyword():
		label = "optional"
	}
	key := fmt.Sprintf("field:%s.%s=%d:%s:%s", field.Parent().FullName(), field.Name(), field.Number(), label, kind)
	if oneof := field.ContainingOneof(); oneof != nil && !oneof.IsSynthetic() {
		key += ":oneof=" + string(oneof.Name())
	}
	key += ":json=" + field.JSONName()
	if field.IsPacked() {
		key += ":packed"
	}
	return key
}

// scalarOrName is the kind of a scalar field, or the full name of the message or enum it holds.
func scalarOrName(field protoreflect.FieldDescriptor) string {
	switch field.Kind() { //nolint:exhaustive // Every kind that is not a message or an enum is a scalar named by its kind.
	case protoreflect.MessageKind, protoreflect.GroupKind:
		return string(field.Message().FullName())
	case protoreflect.EnumKind:
		return string(field.Enum().FullName())
	default:
		return field.Kind().String()
	}
}

// reservedNumbers is the item of a reserved number or range; last is inclusive.
func reservedNumbers(owner protoreflect.FullName, first, last int32) string {
	numbers := strconv.FormatInt(int64(first), 10)
	if last != first {
		numbers += "-" + strconv.FormatInt(int64(last), 10)
	}
	return fmt.Sprintf("reserved:%s:number=%s", owner, numbers)
}
