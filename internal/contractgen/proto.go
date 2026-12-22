package contractgen

import (
	"fmt"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	// The generated packages register their descriptors, the one source of the proto items. A package that is not
	// imported here is a file that TestEveryProtoFileOfTheSDKHasASurface cannot see, so each is imported.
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

// protoFiles says which descriptor files each surface of kind proto is made of, by the Native of its row. A surface
// holds every rpc, message, field, enum and reservation of its files; where two surfaces ride on one file (the log
// sessions and the log service, the metric sessions and the finite metrics, plugin identification and diagnostics in
// the lifecycle service) both hold it, so a change to the file is visible on each. The file paths are the ones the
// generated packages register, and a test fails for a registered file of the SDK that no row names.
//
//nolint:gochecknoglobals // A table, read-only.
var protoFiles = map[string][]string{
	"PluginInfoMajor":   {"proto/v1/lifecycle/lifecycle.proto"},
	"DiagnosticsSchema": {"proto/v1/lifecycle/lifecycle.proto"},
	nativeResource: {
		"proto/resource/v2/domain.proto", "proto/resource/v2/ancillary.proto", "proto/resource/v2/source.proto",
		"proto/v1/common/common.proto",
	},
	"HostConnectionsWire":  {"proto/v1/hostconnections/host_connections.proto"},
	"ExecSessionWire":      {"proto/v1/exec/exec.proto"},
	"LogsSessionWire":      {"proto/v1/logs/logs.proto"},
	"MetricSessionWire":    {"proto/v1/metric/metric.proto"},
	"NetworkerSessionWire": {"proto/v1/networker/networker.proto"},
	nativeMetricFinite:     {"proto/v1/metric/metric.proto"},
	"CredentialWire": {
		"proto/v1/credential/credential.proto", "proto/v1/credential/binding.proto", "proto/v1/credential/host.proto",
	},
	"ActivityWire":      {"proto/v1/activity/activity.proto"},
	"HostGraphWire":     {"proto/v1/hostgraph/host_graph.proto"},
	"SignalsFrameMajor": {"proto/v1/signals/signals.proto", "proto/v1/signals/frame.proto"},
	"LogsV1Major":       {"proto/v1/logs/logs.proto"},
	"LogsV2Major":       {"proto/v2/logs/logs.proto"},
	"SettingsMajor":     {"proto/v1/settings/settings.proto"},
}

// ProtoFiles returns, by the Native of a surface, the descriptor files whose items it holds. The map is a copy.
func ProtoFiles() map[string][]string {
	out := make(map[string][]string, len(protoFiles))
	for native, files := range protoFiles {
		out[native] = slices.Clone(files)
	}
	return out
}

// ProtoSources are the proto surfaces' sources: each reads the registered descriptors of its files.
func ProtoSources() []Source {
	var sources []Source
	for native, files := range protoFiles {
		sources = append(sources, Source{Native: native, Items: func(fs.FS) ([]string, error) {
			var keys []string
			for _, name := range files {
				file, err := protoregistry.GlobalFiles.FindFileByPath(name)
				if err != nil {
					return nil, fmt.Errorf("the descriptor file %s is not registered: %w", name, err)
				}
				keys = append(keys, ProtoFileItems(file)...)
			}
			return keys, nil
		}})
	}
	slices.SortFunc(sources, func(a, b Source) int { return strings.Compare(a.Native, b.Native) })
	return sources
}

// ProtoFileItems is the items of one descriptor file, in no particular order:
//
//	rpc:<service>.<method>:<input>-><output>              a * before a type marks a stream
//	message:<name>
//	field:<message>.<field>=<number>:<label>:<type>[:oneof=<name>]
//	enum:<name>
//	value:<enum>.<value>=<number>
//	reserved:<message or enum>:number=<n>[-<m>] | name=<name>
//
// Names are full names. The label is singular, optional (explicit presence), repeated or map (its type is then
// map<key,value>), and the type is a scalar kind or the full name of a message or an enum. The number, the type, the
// label and the oneof are in the key, so a renumbered, retyped or moved field takes its old key away and is a
// removal. A map entry message is not an item, and the synthetic oneof of a proto3 optional field is not a oneof.
func ProtoFileItems(file protoreflect.FileDescriptor) []string {
	var keys []string
	services := file.Services()
	for i := range services.Len() {
		service := services.Get(i)
		for j := range service.Methods().Len() {
			method := service.Methods().Get(j)
			keys = append(keys, fmt.Sprintf("rpc:%s.%s:%s->%s", service.FullName(), method.Name(),
				streamed(method.IsStreamingClient())+string(method.Input().FullName()),
				streamed(method.IsStreamingServer())+string(method.Output().FullName())))
		}
	}
	keys = appendMessages(keys, file.Messages())
	return appendEnums(keys, file.Enums())
}

func streamed(is bool) string {
	if is {
		return "*"
	}
	return ""
}

func appendMessages(keys []string, messages protoreflect.MessageDescriptors) []string {
	for i := range messages.Len() {
		message := messages.Get(i)
		if message.IsMapEntry() {
			continue
		}
		keys = append(keys, "message:"+string(message.FullName()))
		fields := message.Fields()
		for j := range fields.Len() {
			keys = append(keys, fieldItem(fields.Get(j)))
		}
		for j := range message.ReservedRanges().Len() {
			bounds := message.ReservedRanges().Get(j)
			keys = append(keys, reservedNumbers(message.FullName(), int32(bounds[0]), int32(bounds[1])-1))
		}
		for j := range message.ReservedNames().Len() {
			keys = append(keys, fmt.Sprintf("reserved:%s:name=%s", message.FullName(), message.ReservedNames().Get(j)))
		}
		keys = appendMessages(keys, message.Messages())
		keys = appendEnums(keys, message.Enums())
	}
	return keys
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

func appendEnums(keys []string, enums protoreflect.EnumDescriptors) []string {
	for i := range enums.Len() {
		enum := enums.Get(i)
		keys = append(keys, "enum:"+string(enum.FullName()))
		for j := range enum.Values().Len() {
			value := enum.Values().Get(j)
			keys = append(keys, fmt.Sprintf("value:%s.%s=%d", enum.FullName(), value.Name(), value.Number()))
		}
		for j := range enum.ReservedRanges().Len() {
			bounds := enum.ReservedRanges().Get(j)
			keys = append(keys, reservedNumbers(enum.FullName(), int32(bounds[0]), int32(bounds[1])))
		}
		for j := range enum.ReservedNames().Len() {
			keys = append(keys, fmt.Sprintf("reserved:%s:name=%s", enum.FullName(), enum.ReservedNames().Get(j)))
		}
	}
	return keys
}

// reservedNumbers is the item of a reserved number or range; last is inclusive.
func reservedNumbers(owner protoreflect.FullName, first, last int32) string {
	numbers := strconv.FormatInt(int64(first), 10)
	if last != first {
		numbers += "-" + strconv.FormatInt(int64(last), 10)
	}
	return fmt.Sprintf("reserved:%s:number=%s", owner, numbers)
}
