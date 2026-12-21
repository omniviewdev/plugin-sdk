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
	"strconv"
	"strings"
	"testing"
	"time"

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

// Mask removes host-local Info values and replaces handles and opaque run names. Repeated references to the
// same run keep one name within an answer. When instants is set, timestamps are omitted as well. It also removes the
// incarnation from the resources that a host need not name with one: the two ends of an edge change, in changes, in a
// diff and in a watch, and the resource of a match of a find.
func Mask(message proto.Message, instants bool) {
	mask(message.ProtoReflect(), instants, make(map[string]string))
}

// forgetIncarnations removes the incarnation that a host need not give. A node, a node change, a version and the link
// of a run name the object they are about, and the documentation of the hostgraph package says so.
func forgetIncarnations(message proto.Message) {
	switch typed := message.(type) {
	case *pb.EdgeChange:
		typed.Source = withoutIncarnation(typed.GetSource())
		typed.Target = withoutIncarnation(typed.GetTarget())
	case *pb.Match:
		typed.Resource = withoutIncarnation(typed.GetResource())
	}
}

// withoutIncarnation is a copy of the resource with no incarnation on its reference. It is a copy because the resource
// or its reference may be shared with a node or a link of the same answer, which keeps its incarnation.
func withoutIncarnation(resource *pb.Resource) *pb.Resource {
	held := &pb.Resource{}
	proto.Merge(held, resource)
	if reference := held.GetReference(); reference != nil {
		reference.Incarnation = nil
	}
	return held
}

func mask(message protoreflect.Message, instants bool, runs map[string]string) {
	forgetIncarnations(message.Interface())
	// Range is unordered. Visit fields in schema order so a rollback and its target have stable aliases.
	fields := message.Descriptor().Fields()
	for i := range fields.Len() {
		field := fields.Get(i)
		if !message.Has(field) {
			continue
		}
		value := message.Get(field)
		switch {
		case instants && isInstant(field):
			message.Clear(field)
		case field.Name() == "version" || field.Name() == "promptness":
			message.Clear(field)
		case field.Name() == "handle":
			message.Set(field, protoreflect.ValueOfString(handleMask))
		case field.Name() == "run_id" || field.Name() == "of_run":
			name := value.String()
			if runs[name] == "" {
				runs[name] = "<run-" + strconv.Itoa(len(runs)+1) + ">"
			}
			message.Set(field, protoreflect.ValueOfString(runs[name]))
		case field.Kind() == protoreflect.MessageKind && field.IsList():
			for index := range value.List().Len() {
				mask(value.List().Get(index).Message(), instants, runs)
			}
		case field.Kind() == protoreflect.MessageKind && !field.IsMap():
			mask(value.Message(), instants, runs)
		}
	}
}

const conformanceTimeout = 10 * time.Second

// Conform checks the golden reads, then uses driver to exercise watches and retire the host. The service must
// initially hold [Standard], with the commit at position n stamped [InstantOf](n). Set looseInstants to leave
// timestamps out of the comparison when a reference history cannot reproduce those instants.
//
// A read is held to what the contract of the hostgraph package gives, and to no more. It is not held to the order of
// the edges of a neighbourhood, or to the order of the changes of one kind (resources, relationships or runs) that
// share an instant. It is held to the order of the instants, and to which changes share one: changes that the golden
// answer puts at different instants come at different instants, in the same order, which are the host's own when
// looseInstants leaves the golden ones out. Every other order is compared. It is not held to an incarnation on the
// ends of an edge change or on a match of a find (see [Mask]). Everything else of an answer, the depth and the state
// of a node included, is compared.
func Conform(t testing.TB, conn grpc.ClientConnInterface, looseInstants bool, driver WatchDriver) {
	t.Helper()
	cases, err := Cases()
	if err != nil {
		t.Fatalf("hostgraphtest: the golden fixtures cannot be read: %v", err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), conformanceTimeout)
	defer cancel()
	private := make(map[string]bool)
	for _, step := range Standard().Steps {
		for _, run := range step.Runs {
			private[run.ID] = true
		}
	}
	for _, golden := range cases {
		conformRead(ctx, t, conn, golden, looseInstants, private)
	}
	conformWatches(t, conn, driver)
}

// conformRead holds one read of a host to its golden fixture.
func conformRead(
	ctx context.Context, t testing.TB, conn grpc.ClientConnInterface, golden Case, loose bool, private map[string]bool,
) {
	t.Helper()
	got := golden.Response.ProtoReflect().New().Interface()
	if err := conn.Invoke(ctx, servicePath+golden.Method, golden.Request, got); err != nil {
		t.Errorf("%s: %v", golden.Name, err)
		return
	}
	want := golden.Response
	if problem := unordered(want, got, loose); problem != "" {
		t.Errorf("%s: %s", golden.Name, problem)
	}
	names := make(map[string]string)
	mask(got.ProtoReflect(), loose, names)
	for name := range names {
		if private[name] || strings.HasPrefix(name, "<run-") {
			t.Errorf("%s: the host returned a private run ID or fixture alias", golden.Name)
		}
	}
	Mask(want, loose)
	if !proto.Equal(want, got) {
		t.Errorf(
			"%s: the answer differs from the golden fixture\nwant: %s\ngot:  %s",
			golden.Name,
			text(want),
			text(got),
		)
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
