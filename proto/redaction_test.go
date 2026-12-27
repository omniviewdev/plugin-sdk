// Package proto_test holds the generated messages of every package against rules that no one package can see.
package proto_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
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

const (
	tokenField = "delegation_token"
	token      = "tok-0123456789abcdef0123456789ab"
)

// tokenPaths is every way from a message to a delegation token: the fields to follow, the token last.
func tokenPaths(message protoreflect.MessageDescriptor, seen map[protoreflect.FullName]bool) [][]protoreflect.FieldDescriptor {
	if seen[message.FullName()] {
		return nil
	}
	seen[message.FullName()] = true
	defer delete(seen, message.FullName())
	var paths [][]protoreflect.FieldDescriptor
	fields := message.Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		if field.Name() == tokenField {
			paths = append(paths, []protoreflect.FieldDescriptor{field})
			continue
		}
		next := field.Message()
		if field.IsMap() {
			next = field.MapValue().Message()
		}
		if next == nil {
			continue
		}
		for _, rest := range tokenPaths(next, seen) {
			paths = append(paths, append([]protoreflect.FieldDescriptor{field}, rest...))
		}
	}
	return paths
}

// fill sets the token at the end of path, making every message on the way.
func fill(t *testing.T, message protoreflect.Message, path []protoreflect.FieldDescriptor) {
	t.Helper()
	field := path[0]
	if len(path) == 1 {
		require.Equal(t, protoreflect.BytesKind, field.Kind(), "%s: teach this test its kind", field.FullName())
		require.False(t, field.IsList(), "%s: teach this test a list of tokens", field.FullName())
		message.Set(field, protoreflect.ValueOfBytes([]byte(token)))
		return
	}
	switch {
	case field.IsMap():
		values := message.Mutable(field).Map()
		key := field.MapKey().Default().MapKey()
		value := values.NewValue()
		fill(t, value.Message(), path[1:])
		values.Set(key, value)
	case field.IsList():
		list := message.Mutable(field).List()
		value := list.NewElement()
		fill(t, value.Message(), path[1:])
		list.Append(value)
	default:
		fill(t, message.Mutable(field).Message(), path[1:])
	}
}

func requireNoToken(t *testing.T, where, shown string) {
	t.Helper()
	for name, leak := range map[string]string{
		"text":     token[:8],
		"hex":      fmt.Sprintf("%x", token[:8]),
		"HEX":      fmt.Sprintf("%X", token[:8]),
		"base64":   "dG9rLTAxMjM0",
		"decimal":  fmt.Sprintf("%d %d %d", token[0], token[1], token[2]),
		"Go bytes": fmt.Sprintf("%#x, %#x, %#x", token[0], token[1], token[2]),
	} {
		assert.NotContains(t, shown, leak, "%s shows the token as %s", where, name)
	}
}

// Every proto file of the tree is registered here, so that the test below reads every message.
func TestEveryProtoFileIsRead(t *testing.T) {
	require.NoError(t, fs.WalkDir(os.DirFS(".."), "proto", func(path string, _ fs.DirEntry, err error) error {
		if err == nil && strings.HasSuffix(path, ".proto") {
			_, missing := protoregistry.GlobalFiles.FindFileByPath(path)
			assert.NoError(t, missing, "import the Go package of %s in this test", path)
		}
		return err
	}))
}

// A delegation token is a bearer credential. A message that holds one, itself or in a message inside it, shows it
// through no fmt verb, GoString, slog or encoding/json. String, prototext and protojson read the generated fields
// themselves and cannot be guarded.
func TestNoMessageShowsItsDelegationToken(t *testing.T) {
	found := map[protoreflect.FullName]bool{}
	var visit func(protoreflect.MessageDescriptors)
	visit = func(messages protoreflect.MessageDescriptors) {
		for i := range messages.Len() {
			descriptor := messages.Get(i)
			visit(descriptor.Messages())
			if descriptor.IsMapEntry() {
				continue
			}
			for _, path := range tokenPaths(descriptor, map[protoreflect.FullName]bool{}) {
				found[descriptor.FullName()] = true
				registered, err := protoregistry.GlobalTypes.FindMessageByName(descriptor.FullName())
				require.NoError(t, err)
				message := registered.New()
				fill(t, message, path)
				requireGuarded(t, message.Interface())
			}
		}
	}
	protoregistry.GlobalFiles.RangeFiles(func(file protoreflect.FileDescriptor) bool {
		if strings.HasPrefix(file.Path(), "proto/") {
			visit(file.Messages())
		}
		return true
	})
	// The two that declare the field, so that a walk which finds nothing does not pass.
	require.True(t, found["omniview.resource.v2.ActionInput"])
	require.True(t, found["omniview.sdk.hostconnections.v1.CallRequest"])
}

func requireGuarded(t *testing.T, message any) {
	t.Helper()
	name := fmt.Sprintf("%T", message)
	stringer, ok := message.(fmt.GoStringer)
	if assert.True(t, ok, "%s has no GoString", name) {
		requireNoToken(t, name+" GoString", stringer.GoString())
	}
	// A message inside a slice or a map is written by the one around it, so it is asked there too. A logger that
	// asks no LogValue of what is inside, as the JSON handler of slog, encodes it with encoding/json.
	slice := reflect.Append(reflect.MakeSlice(reflect.SliceOf(reflect.TypeOf(message)), 0, 1), reflect.ValueOf(message))
	for _, value := range []any{message, []any{message}, slice.Interface(), map[string]any{"message": message}} {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%X", "%q", "%d"} {
			requireNoToken(t, name+" "+verb, fmt.Sprintf(verb, value))
		}
		encoded, err := json.Marshal(value)
		require.NoError(t, err)
		requireNoToken(t, fmt.Sprintf("%T in JSON", value), string(encoded))
		for handler, make := range map[string]func(*bytes.Buffer) slog.Handler{
			"text": func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
			"json": func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
		} {
			var out bytes.Buffer
			slog.New(make(&out)).Info("rpc", "message", value)
			requireNoToken(t, fmt.Sprintf("%T slog %s", value, handler), out.String())
		}
	}
}

// Only a message that holds a grant is written otherwise: the rest of them encode as they did.
func TestAMessageWithoutATokenKeepsItsJSON(t *testing.T) {
	input := &resourcepb.ActionInput{Action: "restart"}
	for message, want := range map[any]string{
		input: `{"action":"restart"}`,
		&resourcepb.Request{Version: 5, Operation: &resourcepb.Request_Action{Action: input}}: `{"version":5,"Operation":{"Action":{"action":"restart"}}}`,
		&resourcepb.ActionStreamRequest{Action: input}:                                        `{"action":{"action":"restart"}}`,
	} {
		encoded, err := json.Marshal(message)
		require.NoError(t, err)
		require.JSONEq(t, want, string(encoded))
	}
}
