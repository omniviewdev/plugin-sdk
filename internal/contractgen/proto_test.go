package contractgen_test

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/omniviewdev/plugin-sdk/internal/contractgen"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

type (
	fileProto  = descriptorpb.FileDescriptorProto
	fieldProto = descriptorpb.FieldDescriptorProto
)

// fixtureOption changes the fixture file before it is built, so a test states the one change it makes.
type fixtureOption func(file *fileProto)

func scalar(name string, number int32, kind descriptorpb.FieldDescriptorProto_Type) *fieldProto {
	return &fieldProto{
		Name: proto.String(name), Number: proto.Int32(number), Type: kind.Enum(), JsonName: proto.String(name),
		Label: descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
	}
}

// fixtureFile is one RPC, one enum, and one message with every kind of field and of reservation: a plain field, a
// field with presence, a list, a map, two members of a oneof, an enum, a reserved number and a reserved name.
func fixtureFile(t *testing.T, options ...fixtureOption) protoreflect.FileDescriptor {
	t.Helper()
	optional := scalar("n", 2, descriptorpb.FieldDescriptorProto_TYPE_INT32)
	optional.OneofIndex = proto.Int32(1)
	optional.Proto3Optional = proto.Bool(true)
	list := scalar("tags", 3, descriptorpb.FieldDescriptorProto_TYPE_STRING)
	list.Label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()
	first := scalar("a", 4, descriptorpb.FieldDescriptorProto_TYPE_STRING)
	first.OneofIndex = proto.Int32(0)
	second := scalar("b", 5, descriptorpb.FieldDescriptorProto_TYPE_BOOL)
	second.OneofIndex = proto.Int32(0)
	labels := scalar("labels", 6, descriptorpb.FieldDescriptorProto_TYPE_MESSAGE)
	labels.Label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()
	labels.TypeName = proto.String(".fixture.v1.Ping.LabelsEntry")
	mode := scalar("mode", 7, descriptorpb.FieldDescriptorProto_TYPE_ENUM)
	mode.TypeName = proto.String(".fixture.v1.Mode")

	entry := &descriptorpb.DescriptorProto{
		Name:    proto.String("LabelsEntry"),
		Options: &descriptorpb.MessageOptions{MapEntry: proto.Bool(true)},
		Field: []*fieldProto{
			scalar("key", 1, descriptorpb.FieldDescriptorProto_TYPE_STRING),
			scalar("value", 2, descriptorpb.FieldDescriptorProto_TYPE_INT32),
		},
	}
	message := &descriptorpb.DescriptorProto{
		Name: proto.String("Ping"),
		Field: []*fieldProto{
			scalar("id", 1, descriptorpb.FieldDescriptorProto_TYPE_STRING), first, second, optional, list, labels, mode,
		},
		OneofDecl:  []*descriptorpb.OneofDescriptorProto{{Name: proto.String("choice")}, {Name: proto.String("_n")}},
		NestedType: []*descriptorpb.DescriptorProto{entry},
		ReservedRange: []*descriptorpb.DescriptorProto_ReservedRange{
			{Start: proto.Int32(9), End: proto.Int32(10)}, {Start: proto.Int32(20), End: proto.Int32(23)},
		},
		ReservedName: []string{"old"},
	}
	enum := &descriptorpb.EnumDescriptorProto{
		Name: proto.String("Mode"),
		Value: []*descriptorpb.EnumValueDescriptorProto{
			{Name: proto.String("MODE_UNSPECIFIED"), Number: proto.Int32(0)},
			{Name: proto.String("MODE_FAST"), Number: proto.Int32(1)},
		},
		ReservedRange: []*descriptorpb.EnumDescriptorProto_EnumReservedRange{{Start: proto.Int32(5), End: proto.Int32(5)}},
		ReservedName:  []string{"MODE_OLD"},
	}
	service := &descriptorpb.ServiceDescriptorProto{
		Name: proto.String("Echo"),
		Method: []*descriptorpb.MethodDescriptorProto{{
			Name: proto.String("Say"), InputType: proto.String(".fixture.v1.Ping"),
			OutputType: proto.String(".fixture.v1.Ping"), ServerStreaming: proto.Bool(true),
		}},
	}
	file := &fileProto{
		Name: proto.String("fixture/x.proto"), Package: proto.String("fixture.v1"), Syntax: proto.String("proto3"),
		MessageType: []*descriptorpb.DescriptorProto{message},
		EnumType:    []*descriptorpb.EnumDescriptorProto{enum},
		Service:     []*descriptorpb.ServiceDescriptorProto{service},
	}
	for _, option := range options {
		option(file)
	}
	built, err := protodesc.NewFile(file, nil)
	require.NoError(t, err)
	return built
}

func ping(file *fileProto) *descriptorpb.DescriptorProto { return file.GetMessageType()[0] }

func fieldOf(t *testing.T, file *fileProto, name string) *fieldProto {
	t.Helper()
	for _, candidate := range ping(file).GetField() {
		if candidate.GetName() == name {
			return candidate
		}
	}
	require.FailNow(t, "no field "+name)
	return nil
}

// An RPC, a message, its fields with number, label, type and oneof, the reserved numbers and names, the enum and its
// values: exactly these items and no other, from the descriptor and from nothing else.
func TestProtoFileItemsAreTheDescriptor(t *testing.T) {
	require.ElementsMatch(t, []string{
		"rpc:fixture.v1.Echo.Say:fixture.v1.Ping->*fixture.v1.Ping",
		"message:fixture.v1.Ping",
		"field:fixture.v1.Ping.id=1:singular:string",
		"field:fixture.v1.Ping.n=2:optional:int32",
		"field:fixture.v1.Ping.tags=3:repeated:string",
		"field:fixture.v1.Ping.a=4:singular:string:oneof=choice",
		"field:fixture.v1.Ping.b=5:singular:bool:oneof=choice",
		"field:fixture.v1.Ping.labels=6:map:map<string,int32>",
		"field:fixture.v1.Ping.mode=7:singular:fixture.v1.Mode",
		"reserved:fixture.v1.Ping:number=9",
		"reserved:fixture.v1.Ping:number=20-22",
		"reserved:fixture.v1.Ping:name=old",
		"enum:fixture.v1.Mode",
		"value:fixture.v1.Mode.MODE_UNSPECIFIED=0",
		"value:fixture.v1.Mode.MODE_FAST=1",
		"reserved:fixture.v1.Mode:number=5",
		"reserved:fixture.v1.Mode:name=MODE_OLD",
	}, contractgen.ProtoFileItems(fixtureFile(t)))
}

// breakCase is one change to the fixture: the key that spelled the old shape, and the key that spells the new.
type breakCase struct {
	change fixtureOption
	lost   string
	gained string
}

const (
	idKey     = "field:fixture.v1.Ping.id=1:singular:string"
	sayKey    = "rpc:fixture.v1.Echo.Say:fixture.v1.Ping->*fixture.v1.Ping"
	choiceKey = "field:fixture.v1.Ping.a=4:singular:string"
)

func protoBreaks(t *testing.T) map[string]breakCase {
	t.Helper()
	return map[string]breakCase{
		"a field removed": {
			change: func(f *fileProto) {
				ping(f).Field = slices.DeleteFunc(ping(f).GetField(), func(c *fieldProto) bool { return c.GetName() == "tags" })
			},
			lost: "field:fixture.v1.Ping.tags=3:repeated:string",
		},
		"a field renumbered": {
			change: func(f *fileProto) { fieldOf(t, f, "id").Number = proto.Int32(31) },
			lost:   idKey, gained: "field:fixture.v1.Ping.id=31:singular:string",
		},
		"a field retyped": {
			change: func(f *fileProto) { fieldOf(t, f, "id").Type = descriptorpb.FieldDescriptorProto_TYPE_BYTES.Enum() },
			lost:   idKey, gained: "field:fixture.v1.Ping.id=1:singular:bytes",
		},
		"a field moved into a oneof": {
			change: func(f *fileProto) { fieldOf(t, f, "id").OneofIndex = proto.Int32(0) },
			lost:   idKey, gained: idKey + ":oneof=choice",
		},
		"a field moved out of a oneof": {
			change: func(f *fileProto) { fieldOf(t, f, "a").OneofIndex = nil },
			lost:   choiceKey + ":oneof=choice", gained: choiceKey,
		},
		"a label changed": {
			change: func(f *fileProto) {
				fieldOf(t, f, "id").Label = descriptorpb.FieldDescriptorProto_LABEL_REPEATED.Enum()
			},
			lost: idKey, gained: "field:fixture.v1.Ping.id=1:repeated:string",
		},
		"a reserved number released": {
			change: func(f *fileProto) { ping(f).ReservedRange = ping(f).GetReservedRange()[1:] },
			lost:   "reserved:fixture.v1.Ping:number=9",
		},
		"a reserved name released": {
			change: func(f *fileProto) { ping(f).ReservedName = nil },
			lost:   "reserved:fixture.v1.Ping:name=old",
		},
		"an enum value removed": {
			change: func(f *fileProto) { f.GetEnumType()[0].Value = f.GetEnumType()[0].GetValue()[:1] },
			lost:   "value:fixture.v1.Mode.MODE_FAST=1",
		},
		"an rpc changed to a stream": {
			change: func(f *fileProto) { f.GetService()[0].GetMethod()[0].ClientStreaming = proto.Bool(true) },
			lost:   sayKey, gained: "rpc:fixture.v1.Echo.Say:*fixture.v1.Ping->*fixture.v1.Ping",
		},
		"an rpc removed": {
			change: func(f *fileProto) { f.GetService()[0].Method = nil },
			lost:   sayKey,
		},
	}
}

// What a break looks like in the items. Each change drops the key that spelled the old shape, so the generator reports
// it missing, the drift test fails on it, and the baseline check names it; the new shape is a new key. A reservation
// that is dropped is a break too: its number could be used again.
func TestAProtoBreakNamesTheItem(t *testing.T) {
	const id = "sdk/exec-session@2"
	generate := func(root fs.FS, file protoreflect.FileDescriptor) contractgen.Result {
		result, err := contractgen.GenerateFrom(root, []contractgen.Source{{
			Native: "ExecSessionWire", Items: func(fs.FS) ([]string, error) { return contractgen.ProtoFileItems(file), nil },
		}})
		require.NoError(t, err)
		return result
	}
	first := generate(fstest.MapFS{}, fixtureFile(t))
	committed := fstest.MapFS{}
	for name, data := range first.Files {
		committed[name] = &fstest.MapFile{Data: data}
	}
	baseline := map[string]contract.Snapshot{}
	for _, snapshot := range first.Snapshots {
		baseline[snapshot.ID] = snapshot
	}
	require.Empty(t, contractgen.Against(first.Snapshots, baseline))

	for name, c := range protoBreaks(t) {
		t.Run(name, func(t *testing.T) {
			next := generate(committed, fixtureFile(t, c.change))
			require.Equal(t, map[string][]string{id: {c.lost}}, next.Missing, "the drift test fails on it")

			// Whoever answers that by deleting the item from the snapshot file meets the baseline check.
			edited := snapshotNamed(t, next, id)
			edited.Items = slices.DeleteFunc(slices.Clone(edited.Items), func(item contract.Item) bool {
				return item.Key == c.lost
			})
			problems := contractgen.Against([]contract.Snapshot{edited}, baseline)
			require.True(t, slices.ContainsFunc(problems, func(p string) bool {
				return strings.Contains(p, id) && strings.Contains(p, c.lost)
			}), "the baseline check names the item: %v", problems)

			if c.gained != "" {
				var keys []string
				for _, item := range snapshotNamed(t, next, id).Items {
					keys = append(keys, item.Key)
				}
				require.Contains(t, keys, c.gained)
			}
		})
	}

	t.Run("a field added is a new item", func(t *testing.T) {
		next := generate(committed, fixtureFile(t, func(f *fileProto) {
			ping(f).Field = append(ping(f).GetField(), scalar("extra", 40, descriptorpb.FieldDescriptorProto_TYPE_STRING))
		}))
		require.Empty(t, next.Missing)
		require.Empty(t, contractgen.Against(next.Snapshots, baseline))
		got := snapshotNamed(t, next, id)
		require.Equal(t, 1, got.Revision)
		require.Contains(t, got.Items, contract.Item{Key: "field:fixture.v1.Ping.extra=40:singular:string", Since: 1})
	})
}

func snapshotNamed(t *testing.T, result contractgen.Result, id string) contract.Snapshot {
	t.Helper()
	for _, snapshot := range result.Snapshots {
		if snapshot.ID == id {
			return snapshot
		}
	}
	require.FailNow(t, "no snapshot "+id)
	return contract.Snapshot{}
}

// The same descriptor always gives the same items, whatever order the declarations came in.
func TestProtoItemsDoNotDependOnDeclarationOrder(t *testing.T) {
	want := contractgen.ProtoFileItems(fixtureFile(t))
	shuffled := contractgen.ProtoFileItems(fixtureFile(t, func(f *fileProto) {
		slices.Reverse(ping(f).GetField())
		slices.Reverse(ping(f).GetReservedRange())
		slices.Reverse(f.GetEnumType()[0].GetValue()[1:])
	}))
	require.ElementsMatch(t, want, shuffled)
}

// Every descriptor of the SDK's own proto packages belongs to at least one surface, so a new file, with its messages,
// cannot be left out of the index; and every file a surface names is registered.
func TestEveryProtoFileOfTheSDKHasASurface(t *testing.T) {
	owned := map[string]bool{}
	table := map[string]bool{}
	for _, surface := range contract.Surfaces() {
		table[surface.Native] = true
	}
	for native, files := range contractgen.ProtoFiles() {
		require.True(t, table[native], "%s names no surface of the table", native)
		for _, name := range files {
			owned[name] = true
			_, err := protoregistry.GlobalFiles.FindFileByPath(name)
			require.NoError(t, err, "%s: %s is not registered", native, name)
		}
	}
	protoregistry.GlobalFiles.RangeFiles(func(file protoreflect.FileDescriptor) bool {
		if strings.HasPrefix(file.Path(), "proto/") {
			require.True(t, owned[file.Path()], "%s belongs to no surface: add it to the table of proto files", file.Path())
		}
		return true
	})
}

// The recent additions are in the snapshots: the signals stream, a patch with an absent expectation, the presentation
// of a type, and the tools service is nowhere.
func TestRecentProtoAdditionsAreInTheSnapshots(t *testing.T) {
	result, err := contractgen.Generate(os.DirFS(moduleRoot(t)))
	require.NoError(t, err)
	keys := func(id string) []string {
		var out []string
		for _, item := range snapshotNamed(t, result, id).Items {
			out = append(out, item.Key)
		}
		return out
	}
	const signals, resource = "omniview.sdk.signals.v1.", "omniview.resource.v2."
	require.Contains(t, keys("sdk/signals@1"),
		"rpc:"+signals+"SignalsPlugin.Open:*"+signals+"OpenInput->*"+signals+"OpenOutput")
	got := keys("sdk/resource@5")
	require.Contains(t, got, "field:"+resource+"FieldChange.expected_absent=5:singular:bool")
	require.Contains(t, got, "field:"+resource+"MutationInput.patch=7:repeated:"+resource+"FieldChange")
	require.Contains(t, got, "field:"+resource+"Capability.patch=5:singular:bool")
	require.Contains(t, got, "field:"+resource+"ResourceType.presentation=21:singular:"+resource+"TypePresentation")
	for _, snapshot := range result.Snapshots {
		for _, item := range snapshot.Items {
			require.NotContains(t, item.Key, "tools", "the tools proto is gone")
		}
	}
	require.NotEmpty(t, keys("sdk/exec-session@2"))
}
