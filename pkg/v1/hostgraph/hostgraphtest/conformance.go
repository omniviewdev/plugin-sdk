package hostgraphtest

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	pb "github.com/omniviewdev/plugin-sdk/proto/v1/hostgraph"
)

// The golden wire fixtures. Each is one call of the HostGraph service against [Standard]: the request and the
// response, as protojson. A host implementation is held to them with [Conform]; the in-memory host of this package
// is held to them by its own tests, which also write them (see UpdateEnvironment).
//
//go:embed fixtures/*.json
var fixtures embed.FS

// UpdateEnvironment names the environment variable that makes the fixture test of this package write the fixtures
// from the answers of the in-memory host, instead of comparing with them.
const UpdateEnvironment = "HOSTGRAPH_UPDATE"

// handleMask is what Conform puts in place of every handle: a handle is fresh in every answer, so no two are equal.
const handleMask = "<handle>"

const servicePath = "/omniview.hostgraph.v1.HostGraph/"

// Case is one golden call of the HostGraph service.
type Case struct {
	// Name is the name of the fixture file, without its extension.
	Name string
	// Method is the method of the HostGraph service, such as "Neighbourhood".
	Method string
	// Request is the request message of the call and Response the response the host is held to.
	Request  proto.Message
	Response proto.Message
}

type fixture struct {
	Method   string          `json:"method"`
	Request  json.RawMessage `json:"request"`
	Response json.RawMessage `json:"response"`
}

// Cases reads the golden fixtures. The server that answers them holds [Standard].
func Cases() ([]Case, error) {
	names, err := fs.Glob(fixtures, "fixtures/*.json")
	if err != nil {
		return nil, err
	}
	slices.Sort(names)
	cases := make([]Case, 0, len(names))
	for _, name := range names {
		data, readErr := fixtures.ReadFile(name)
		if readErr != nil {
			return nil, readErr
		}
		decoded, decodeErr := decodeCase(strings.TrimSuffix(path.Base(name), ".json"), data)
		if decodeErr != nil {
			return nil, fmt.Errorf("%s: %w", name, decodeErr)
		}
		cases = append(cases, decoded)
	}
	return cases, nil
}

// Messages makes an empty request and an empty response of a unary method of the HostGraph service.
func Messages(method string) (proto.Message, proto.Message, error) {
	service := pb.File_proto_v1_hostgraph_host_graph_proto.Services().ByName("HostGraph")
	described := service.Methods().ByName(protoreflect.Name(method))
	if described == nil || described.IsStreamingServer() {
		return nil, nil, fmt.Errorf("the service has no unary method %q", method)
	}
	input, err := protoregistry.GlobalTypes.FindMessageByName(described.Input().FullName())
	if err != nil {
		return nil, nil, fmt.Errorf("the request of %q is not registered: %w", method, err)
	}
	output, err := protoregistry.GlobalTypes.FindMessageByName(described.Output().FullName())
	if err != nil {
		return nil, nil, fmt.Errorf("the response of %q is not registered: %w", method, err)
	}
	return input.New().Interface(), output.New().Interface(), nil
}

func decodeCase(name string, data []byte) (Case, error) {
	var held fixture
	if err := json.Unmarshal(data, &held); err != nil {
		return Case{}, err
	}
	request, response, err := Messages(held.Method)
	if err != nil {
		return Case{}, err
	}
	if err = protojson.Unmarshal(held.Request, request); err != nil {
		return Case{}, err
	}
	if err = protojson.Unmarshal(held.Response, response); err != nil {
		return Case{}, err
	}
	return Case{Name: name, Method: held.Method, Request: request, Response: response}, nil
}

// EncodeCase writes a case as a fixture: its messages as protojson, written with sorted keys and an indent so that a
// change to a message is a change to a line.
func EncodeCase(method string, request, response proto.Message) ([]byte, error) {
	var out fixture
	out.Method = method
	for _, part := range []struct {
		message proto.Message
		into    *json.RawMessage
	}{{request, &out.Request}, {response, &out.Response}} {
		raw, err := protojson.Marshal(part.message)
		if err != nil {
			return nil, err
		}
		var generic any
		if err = json.Unmarshal(raw, &generic); err != nil {
			return nil, err
		}
		if *part.into, err = json.Marshal(generic); err != nil {
			return nil, err
		}
	}
	return json.MarshalIndent(out, "", "  ")
}

// isInstant says whether a field holds one timestamp.
func isInstant(field protoreflect.FieldDescriptor) bool {
	if field.Kind() != protoreflect.MessageKind || field.IsList() {
		return false
	}
	return field.Message().FullName() == "google.protobuf.Timestamp"
}

// Mask puts the mask in place of every handle of a message, and, when instants is set, clears every instant of it.
func Mask(message proto.Message, instants bool) {
	mask(message.ProtoReflect(), instants)
}

func mask(message protoreflect.Message, instants bool) {
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		switch {
		case instants && isInstant(field):
			message.Clear(field)
		case field.Kind() == protoreflect.StringKind && field.Name() == "handle" && !field.IsList():
			message.Set(field, protoreflect.ValueOfString(handleMask))
		case field.Kind() == protoreflect.MessageKind && field.IsList():
			for i := range value.List().Len() {
				mask(value.List().Get(i).Message(), instants)
			}
		case field.Kind() == protoreflect.MessageKind && !field.IsMap():
			mask(value.Message(), instants)
		}
		return true
	})
}

// Conform holds the HostGraph service on conn to the golden cases. The service must hold [Standard], with the commit at
// position n stamped [InstantOf](n). A host whose reference history cannot reproduce the instants of the commits sets
// looseInstants: the instants of an answer are then left out of the comparison. Handles are never compared.
func Conform(t testing.TB, conn grpc.ClientConnInterface, looseInstants bool) {
	t.Helper()
	cases, err := Cases()
	if err != nil {
		t.Fatalf("hostgraphtest: the golden fixtures cannot be read: %v", err)
	}
	for _, golden := range cases {
		got := golden.Response.ProtoReflect().New().Interface()
		if err = conn.Invoke(context.Background(), servicePath+golden.Method, golden.Request, got); err != nil {
			t.Errorf("%s: %v", golden.Name, err)
			continue
		}
		want := proto.Clone(golden.Response)
		Mask(got, looseInstants)
		Mask(want, looseInstants)
		if !proto.Equal(want, got) {
			t.Errorf(
				"%s: the answer differs from the golden fixture\nwant: %s\ngot:  %s",
				golden.Name,
				text(want),
				text(got),
			)
		}
	}
}

func text(message proto.Message) string {
	return protojson.MarshalOptions{Multiline: true, Indent: "  "}.Format(message)
}

var errNoFixtures = errors.New("hostgraphtest: no golden fixtures")

// Names lists the names of the golden cases.
func Names() ([]string, error) {
	cases, err := Cases()
	if err != nil {
		return nil, err
	}
	if len(cases) == 0 {
		return nil, errNoFixtures
	}
	names := make([]string, len(cases))
	for i := range cases {
		names[i] = cases[i].Name
	}
	return names, nil
}
