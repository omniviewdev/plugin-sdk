// Package compat holds this SDK against the releases that hosts and plugins in use are built on. A test beside the
// code cannot show what an earlier side does with an answer of today, because the earlier code is not there.
package compat_test

import (
	"bufio"
	"context"
	"errors"
	"maps"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/interceptors"
	"github.com/omniviewdev/plugin-sdk/pkg/link"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourceplugin "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/networker"
)

// strict are the services whose reader refuses a field that it does not know.
func strict() []protoreflect.FullName {
	return []protoreflect.FullName{"omniview.resource.v2", "omniview.sdk.networker.v1"}
}

// A release that is out is held against from the next one on: hosts and plugins built on it stay in use.
func TestTheLastReleaseIsHeldAgainst(t *testing.T) {
	changelog, err := os.ReadFile("../../CHANGELOG.md")
	require.NoError(t, err)
	released := regexp.MustCompile(`(?m)^## (v\d+\.\d+\.\d+) `).FindAllStringSubmatch(string(changelog), 2)
	require.Len(t, released, 2)
	// The newest section is written before its tag, so a file for it cannot be asked for yet.
	_, newest := os.Stat("released/" + released[0][1] + ".mod")
	_, before := os.Stat("released/" + released[1][1] + ".mod")
	require.True(t, newest == nil || before == nil,
		"released/%s.mod is not there: hack/release.sh <next version> --write adds it", released[1][1])
}

func TestReleasesAndThisSDKReadEachOther(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program for each release")
	}
	releases, err := filepath.Glob("released/v*.mod")
	require.NoError(t, err)
	require.NotEmpty(t, releases)
	for _, release := range releases {
		name := strings.TrimSuffix(filepath.Base(release), ".mod")
		t.Run(name, func(t *testing.T) {
			program := build(t, filepath.Base(release))
			t.Run("a host of the release reads a plugin of this SDK", func(t *testing.T) {
				answers := &fields{seen: map[protoreflect.FullName]bool{}}
				address := serveThisSDK(t, answers.record, answers.recordStream)
				require.Equal(t, networker.ReasonTargetScaledToZero, refusedStart(t, address))
				require.Equal(t, types.ConnectionWaitsForLogin, checked(t, address))
				require.Equal(t, oneClient, started(t, address))
				found, follows := answered(t, address)
				require.Equal(t, movedTo, found)
				require.True(t, follows)
				sent, _ := readWithThisSDK(t, address)
				streamWithThisSDK(t, address)
				maps.Copy(sent, answers.all())
				for _, item := range newItems(t, program) {
					require.Contains(t, sent, item, "it is new since %s, and nothing here sends it: add it to the "+
						"plugin or the calls in this file, or no test shows that a side of %s is not sent it", name, name)
				}
				out, refused := exec.CommandContext(t.Context(), program, "host", address).Output()
				require.NoError(t, refused, "a host of %s refuses what this SDK sends without its announcement:\n%s", name, out)
			})
			t.Run("this SDK reads a plugin of the release", func(t *testing.T) {
				address := serveRelease(t, program)
				_, found := readWithThisSDK(t, address)
				// What a release does not say is not said, never a no.
				require.Empty(t, found.ReadKinds)
				require.NotEmpty(t, found.Sources)
				require.Equal(t, signals.ReachUnknown, found.Sources[0].Reach)
				require.Empty(t, found.Sources[0].ID)
				require.Equal(t, networker.ReasonUnspecified, refusedStart(t, address))
				require.Empty(t, checked(t, address))
				require.Empty(t, started(t, address))
				token, goes := answered(t, address)
				require.Empty(t, token)
				require.False(t, goes)
			})
		})
	}
}

func build(t *testing.T, modfile string) string {
	t.Helper()
	program := filepath.Join(t.TempDir(), "released")
	command := exec.CommandContext(t.Context(), "go", "build", "-modfile="+modfile, "-o", program, ".")
	command.Dir = "released"
	command.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=-mod=readonly")
	out, err := command.CombinedOutput()
	require.NoError(t, err, "%s", out)
	return program
}

// serveRelease runs the plugin of the release until the test ends.
func serveRelease(t *testing.T, program string) string {
	t.Helper()
	command := exec.CommandContext(t.Context(), program, "plugin")
	out, err := command.StdoutPipe()
	require.NoError(t, err)
	require.NoError(t, command.Start())
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})
	address, err := bufio.NewReader(out).ReadString('\n')
	require.NoError(t, err)
	return strings.TrimSpace(address)
}

// newItems are the fields and enum values of the strict services that the release does not know, in the messages and
// enums that it does know. What is inside a new message is held back with the field that carries it.
func newItems(t *testing.T, program string) []protoreflect.FullName {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), program, "describe").Output()
	require.NoError(t, err)
	var set descriptorpb.FileDescriptorSet
	require.NoError(t, proto.Unmarshal(out, &set))
	files, err := protodesc.NewFiles(&set)
	require.NoError(t, err)
	known := func(name protoreflect.FullName) bool {
		_, missing := files.FindDescriptorByName(name)
		return missing == nil
	}
	var found []protoreflect.FullName
	for _, name := range spoken() {
		descriptor, missing := protoregistry.GlobalFiles.FindDescriptorByName(name)
		require.NoError(t, missing)
		if !known(name) {
			continue
		}
		switch d := descriptor.(type) {
		case protoreflect.MessageDescriptor:
			for i := range d.Fields().Len() {
				if field := d.Fields().Get(i).FullName(); !known(field) {
					found = append(found, field)
				}
			}
		case protoreflect.EnumDescriptor:
			for i := range d.Values().Len() {
				if value := d.Values().Get(i).FullName(); !known(value) {
					found = append(found, value)
				}
			}
		}
	}
	return found
}

// spoken are the messages and enums that a request or an answer of the strict services can hold.
func spoken() []protoreflect.FullName {
	seen := map[protoreflect.FullName]bool{}
	var names []protoreflect.FullName
	var add func(protoreflect.MessageDescriptor)
	add = func(message protoreflect.MessageDescriptor) {
		if seen[message.FullName()] {
			return
		}
		seen[message.FullName()] = true
		names = append(names, message.FullName())
		for i := range message.Fields().Len() {
			field := message.Fields().Get(i)
			if field.Message() != nil {
				add(field.Message())
			}
			if enum := field.Enum(); enum != nil && !seen[enum.FullName()] {
				seen[enum.FullName()] = true
				names = append(names, enum.FullName())
			}
		}
	}
	for _, name := range strict() {
		protoregistry.GlobalFiles.RangeFilesByPackage(name, func(file protoreflect.FileDescriptor) bool {
			for i := range file.Services().Len() {
				methods := file.Services().Get(i).Methods()
				for j := range methods.Len() {
					add(methods.Get(j).Input())
					add(methods.Get(j).Output())
				}
			}
			return true
		})
	}
	return names
}

// fields collects what a server answered. A resource client reads an answer through an envelope of its own, which a
// client interceptor cannot look into.
type fields struct {
	mu   sync.Mutex
	seen map[protoreflect.FullName]bool
}

func (f *fields) record(
	ctx context.Context, request any, _ *grpc.UnaryServerInfo, handle grpc.UnaryHandler,
) (any, error) {
	answer, err := handle(ctx, request)
	if message, ok := answer.(proto.Message); ok && err == nil {
		f.mu.Lock()
		defer f.mu.Unlock()
		collect(message.ProtoReflect(), f.seen)
	}
	return answer, err
}

// recordStream collects what a server sends on its streams.
func (f *fields) recordStream(
	srv any, stream grpc.ServerStream, _ *grpc.StreamServerInfo, handle grpc.StreamHandler,
) error {
	return handle(srv, recordedStream{ServerStream: stream, fields: f})
}

type recordedStream struct {
	grpc.ServerStream
	fields *fields
}

func (s recordedStream) SendMsg(message any) error {
	if sent, ok := message.(proto.Message); ok {
		s.fields.mu.Lock()
		collect(sent.ProtoReflect(), s.fields.seen)
		s.fields.mu.Unlock()
	}
	return s.ServerStream.SendMsg(message)
}

func (f *fields) all() map[protoreflect.FullName]bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.seen)
}

// serveThisSDK is a plugin that sends every field that a release in the list does not know.
func serveThisSDK(t *testing.T, record grpc.UnaryServerInterceptor, streamed grpc.StreamServerInterceptor) string {
	t.Helper()
	ready, updates := make(chan struct{}), make(chan networker.ForwarderUpdate)
	close(ready)
	forward := func(
		context.Context, *types.PluginContext, networker.ResourcePortForwardHandlerOpts,
	) (*networker.ForwarderResult, error) {
		return &networker.ForwarderResult{Ready: ready, ErrCh: make(chan error), Updates: updates}, nil
	}
	refuse := func(
		context.Context, *types.PluginContext, networker.ResourcePortForwardHandlerOpts,
	) (*networker.ForwarderResult, error) {
		return nil, &networker.EndError{
			Reason: networker.ReasonTargetScaledToZero, Err: resourcev2.NewError("UNAVAILABLE", ""),
		}
	}
	manager := networker.NewManager(networker.ManagerConfig{}, networker.PluginOpts{
		ResourceForwarders: map[string]networker.ResourceForwarder{
			"thing": networker.ResourceForwarderFunc(forward), "refused": networker.ResourceForwarderFunc(refuse),
		},
	})
	t.Cleanup(manager.StopAll)
	session, err := manager.StartResourcePortForwardSession(
		&types.PluginContext{Context: t.Context()}, startOf("thing"))
	require.NoError(t, err)
	updates <- networker.ForwarderUpdate{
		Reconnecting: true, Reason: networker.ReasonTunnelLost,
	}
	require.Eventually(t, func() bool {
		now, gone := manager.GetPortForwardSession(nil, session.ID)
		return gone == nil && now.Reconnecting
	}, 5*time.Second, time.Millisecond)

	listener, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	require.NoError(t, err)
	server := grpc.NewServer(append(resourceplugin.ServerOptions(),
		grpc.ChainUnaryInterceptor(interceptors.UnaryPluginContext(), record), grpc.ChainStreamInterceptor(streamed))...)
	require.NoError(t, (&networker.Plugin{Impl: manager}).GRPCServer(nil, server))
	resources := &resourceplugin.GRPCPlugin{Impl: planner{}}
	resources.BindConnections(binder{})
	require.NoError(t, resources.GRPCServer(nil, server))
	signalsplugin.RegisterServer(server, finder{}, signalsplugin.WithConnections(connections{}))
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	return listener.Addr().String()
}

func startOf(key string) networker.PortForwardSessionOptions {
	return networker.PortForwardSessionOptions{
		Protocol: networker.PortForwardProtocolTCP, ConnectionType: networker.PortForwardConnectionTypeResource,
		Connection: networker.PortForwardResourceConnection{PluginID: "compat", ResourceKey: key, ResourceID: "one"},
		RemotePort: 80,
	}
}

// refusedStart is what a host of this SDK makes of a start that the plugin refuses: its class, and why if it says so.
func refusedStart(t *testing.T, address string) networker.Reason {
	t.Helper()
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(sdk.ClientPluginContextInterceptor(nil)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	raw, err := (&networker.Plugin{}).GRPCClient(t.Context(), nil, conn)
	require.NoError(t, err)
	sessions, ok := raw.(*networker.PluginClient)
	require.True(t, ok)
	_, err = sessions.StartPortForwardSession(
		&types.PluginContext{RequestID: "compat", Context: t.Context()}, startOf("refused"))
	require.Equal(t, "UNAVAILABLE", resourcev2.ErrorCode(err))
	var end *networker.EndError
	if !errors.As(err, &end) {
		return networker.ReasonUnspecified
	}
	return end.Reason
}

// finder says everything that can be said of a found source, and more sources than a release shows. The signals
// readers skip what they do not know in an answer, so nothing of it is announced.
type finder struct{ signals.Provider }

func (finder) FindSources(context.Context, signals.FindSourcesRequest) (signals.FoundSources, error) {
	out := signals.FoundSources{ReadKinds: []string{"Service"}}
	for i := range signals.MaxFoundSources + 1 {
		out.Sources = append(out.Sources, signals.FoundSource{
			Type: "prometheus", Name: strconv.Itoa(i), ID: strconv.Itoa(i), Reach: signals.ReachInside, ObjectKind: "Service",
		})
	}
	return out, nil
}

type connections struct{}

func (connections) WithConnection(
	ctx context.Context, route resourcev2.AccessRoute, fn func(context.Context, types.Connection) error,
) error {
	return fn(ctx, types.Connection{ID: route.Connection})
}

type provider struct{}

func (provider) Catalog(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	complete := resourcev2.Coverage{Kind: "complete", Paths: []string{}}
	return resourcev2.Catalog{
		Provider: "compat", Revision: "1", Coverage: complete,
		Types: []resourcev2.ResourceType{{
			Type:               "thing",
			IdentityDimensions: []resourcev2.Dimension{},
			QueryDimensions:    []resourcev2.Dimension{},
			Representations:    []resourcev2.Representation{{ID: "document", Revision: "1"}},
			Capabilities:       []resourcev2.Capability{},
			DeletesContents:    true,
			Writes:             []resourcev2.WriteDeclaration{{Verb: resourcev2.VerbCreate, Consent: []byte("{}")}},
			Plural:             "Things",
			Presentation: &resourcev2.TypePresentation{
				LeavingField: resourcev2.FieldPath{"metadata", "deletionTimestamp"},
			},
			// A kind that a release does not know must not reach it: its host would refuse the whole catalog.
			Keys: []link.KeyField{
				{Kind: link.KindAWSVPCID, Path: "spec.vpc"}, {Kind: link.KindGitCommit, Path: "status.commit"},
			},
		}},
	}, nil
}

// The checks of a connection. JSON has no descriptor to list what is new in it, so the call itself is the test.
func (provider) LoadConnections(context.Context) ([]types.Connection, error) {
	return []types.Connection{{ID: "one"}}, nil
}

func (provider) GetConnection(_ context.Context, id string) (types.Connection, error) {
	return types.Connection{ID: id}, nil
}

func (provider) StartConnection(ctx context.Context, id string) (types.ConnectionStatus, error) {
	if accepted, _ := resourcev2.AcceptedTarget(ctx); id == "moved" && accepted != movedTo {
		return types.ConnectionStatus{}, resourcev2.NewReplaced(movedTo)
	}
	status := pending(id)
	status.ClientID = oneClient
	return status, nil
}

func (provider) Write(context.Context, resourcev2.WriteRequest) (resourcev2.RunAnswer, error) {
	return resourcev2.RunAnswer{Refused: &resourcev2.Refusal{Reason: resourcev2.Reason{Code: "CONFLICT"}}}, nil
}

func (provider) ObserveRun(context.Context, resourcev2.RunRef) resourcev2.RunAnswer {
	return resourcev2.RunAnswer{Refused: &resourcev2.Refusal{Reason: resourcev2.Reason{Code: "CONFLICT"}}}
}

func (provider) StopConnection(_ context.Context, id string) (types.Connection, error) {
	return types.Connection{ID: id}, nil
}

func (provider) CheckConnection(_ context.Context, id string) (types.ConnectionStatus, error) {
	if id == "moved" {
		return types.ConnectionStatus{}, resourcev2.NewReplaced(movedTo)
	}
	return pending(id), nil
}

func (provider) GetConnectionStatus(_ context.Context, id string) (types.ConnectionStatus, error) {
	return pending(id), nil
}

func pending(id string) types.ConnectionStatus {
	return types.ConnectionStatus{
		Connection: &types.Connection{ID: id}, Status: types.ConnectionStatusPending,
		WaitsFor: types.ConnectionWaitsForLogin,
	}
}

// checked is what a host of this SDK reads of a connection that is not up yet.
func checked(t *testing.T, address string) types.ConnectionWait {
	t.Helper()
	client := dialConnections(t, address)
	status, err := client.CheckConnection(t.Context(), "one")
	require.NoError(t, err)
	require.Equal(t, types.ConnectionStatusPending, status.Status)
	state, err := client.GetConnectionStatus(t.Context(), "one")
	require.NoError(t, err)
	require.Equal(t, status, state, "the state says what the check says")
	return status.WaitsFor
}

// oneClient is the ID that the plugin of this SDK gives its client.
const oneClient = "one-client"

// started is what a host of this SDK reads of the client that a start speaks of.
func started(t *testing.T, address string) string {
	t.Helper()
	status, err := dialConnections(t, address).StartConnection(t.Context(), "one")
	require.NoError(t, err)
	require.Equal(t, types.ConnectionStatusPending, status.Status)
	return status.ClientID
}

// movedTo is what the plugin of this SDK finds behind the connection "moved".
const movedTo = "sha256:another"

// answered is what a host of this SDK reads of a connection that reaches another system: what its check found, and
// whether the start that a person has answered for goes there.
func answered(t *testing.T, address string) (string, bool) {
	t.Helper()
	client := dialConnections(t, address)
	client.Announce(resourcev2.FeatureConnectionAccepted)
	_, checked := client.CheckConnection(t.Context(), "moved")
	require.Equal(t, "RESET_REQUIRED", resourcev2.ErrorCode(checked))
	_, err := client.StartConnection(resourcev2.WithAcceptedTarget(t.Context(), movedTo), "moved")
	if err != nil {
		require.Equal(t, "RESET_REQUIRED", resourcev2.ErrorCode(err), "it is refused for the move, and not for the answer")
	}
	return resourcev2.FoundTarget(checked), err == nil
}

func dialConnections(t *testing.T, address string) *resourceplugin.Client {
	t.Helper()
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithUnaryInterceptor(sdk.ClientPluginContextInterceptor(nil)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return resourceplugin.NewClient(conn)
}

// event is one event of a streaming action.
type event = action.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation]

// StreamAction ends in a refusal that the SDK sends with its proof, to a host that reads it.
func (provider) StreamAction(
	ctx context.Context, _ resourcev2.ActionRequest,
	events chan<- event,
) error {
	ready := event{Type: action.EventReady}
	select {
	case events <- ready:
		return resourcev2.WriteRefused(resourcev2.NewError("FORBIDDEN", "no"))
	case <-ctx.Done():
		return ctx.Err()
	}
}

// streamWithThisSDK runs the streaming action as a host of this SDK. Only a plugin of this SDK serves it.
func streamWithThisSDK(t *testing.T, address string) {
	t.Helper()
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(sdk.ClientPluginContextInterceptor(nil)))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	resources := resourceplugin.NewClient(conn)
	route := resourcev2.AccessRoute{Connection: "one"}
	catalog, err := resources.Catalog(t.Context(), resourcev2.CatalogRequest{Route: route})
	require.NoError(t, err)
	events := make(chan event, 2)
	err = resources.StreamAction(resourcev2.WithCatalogRevision(t.Context(), catalog.Revision), resourcev2.ActionRequest{
		Route: route, Action: "rebuild", Input: resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}},
	}, events)
	require.NoError(t, err)
	require.Len(t, events, 2)
	<-events
	require.True(t, resourcev2.IsWriteRefused((<-events).Error))
}

// GetActions answers one action that says all that the descriptors of today can say of whom they are for.
func (provider) GetActions(_ context.Context, _ resourcev2.AccessRoute, typ string) ([]action.Descriptor, error) {
	if typ == "" {
		return []action.Descriptor{{
			ID: "rebuild", Label: "Rebuild", Scope: action.ScopeConnection, Effect: action.EffectWrite, Streaming: true,
			ParamsSchema: &action.Schema{},
		}, drain()}, nil
	}
	return []action.Descriptor{{
		ID: "restart", Label: "Restart", Scope: action.ScopeInstance, Effect: action.EffectWrite,
		ParamsSchema: &action.Schema{}, Presentation: &action.Presentation{AgentOnly: true},
	}, {
		ID: "suspend", Label: "Suspend", Scope: action.ScopeInstance, Effect: action.EffectWrite, ReversedBy: "resume",
	}, {
		ID: "resume", Label: "Resume", Scope: action.ScopeInstance, Effect: action.EffectWrite,
	}}, nil
}

// drain is an action on what a person chose. Only a host that says it plans is offered it.
func drain() action.Descriptor {
	return action.Descriptor{
		ID: "drain", Label: "Drain", Scope: action.ScopeConnection, Effect: action.EffectWrite, ConnectionOwner: "owner",
		Accepts: &action.Accepts{Types: []string{"thing"}, Selection: action.SelectMany},
	}
}

func chosen(id string) resourcev2.ResourceReference {
	incarnation := "uid-" + id
	return resourcev2.ResourceReference{
		Address:     resourcev2.ResourceAddress{Provider: "p", Authority: "a", Type: "thing", ID: id},
		Incarnation: &incarnation,
	}
}

type binder struct{}

func (binder) Context(ctx context.Context, _ string, _ resourcev2.AccessRoute, _ []byte) (context.Context, error) {
	return ctx, nil
}

func (binder) PlanContext(
	ctx context.Context, _ string, _ resourcev2.AccessRoute, _ []byte,
) (context.Context, error) {
	return ctx, nil
}

// planner is the provider that also says that it plans.
type planner struct{ provider }

func (p planner) Features(ctx context.Context) (resourcev2.FeatureSet, error) {
	features, err := resourcev2.DetectFeatures(ctx, p.provider)
	features.Traits = append(features.Traits, resourcev2.FeatureActionPlan, resourcev2.FeatureWrites)
	return features, err
}

// Action is what a provider with actions has. An action that is planned is never run by it.
func (planner) Action(context.Context, resourcev2.ActionRequest) (resourcev2.Value, error) {
	return resourcev2.Value{}, resourcev2.NewError("UNSUPPORTED", "")
}

// PlanAction answers a plan that says all that a plan can say.
func (planner) PlanAction(_ context.Context, in resourcev2.ActionRequest) (resourcev2.ActionPlan, error) {
	return resourcev2.ActionPlan{
		Targets: []resourcev2.PlanTarget{{
			Reference: in.Chosen[0], Revision: "1",
			Changes: []resourcev2.PlanChange{{
				Path: "/spec/paused", Op: resourcev2.PlanAdd, Value: &resourcev2.Value{Kind: "bool", Bool: true},
			}},
		}},
		Skipped:  []resourcev2.PlanSkip{{Reference: in.Chosen[1], Reason: "Already so"}},
		Warnings: []string{"w"}, Blockers: []string{"b"},
	}, nil
}

func planWithThisSDK(t *testing.T, resources *resourceplugin.Client) {
	t.Helper()
	declared := drain()
	_, err := resources.PlanAction(t.Context(), resourcev2.ActionRequest{
		Route: resourcev2.AccessRoute{Connection: "one"}, Action: declared.ID, ExpectedDescriptor: &declared,
		Input:           resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}},
		DelegationToken: resourcev2.DelegationToken("0123456789abcdef0123456789abcdef"),
		Chosen:          []resourcev2.ResourceReference{chosen("a"), chosen("b")},
	})
	require.NoError(t, err, "%#v", err)
}

// readWithThisSDK makes the calls of a host of this SDK, and answers with every field and enum value that was sent, by
// it or to it.
func readWithThisSDK(t *testing.T, address string) (map[protoreflect.FullName]bool, signals.FoundSources) {
	t.Helper()
	sent := map[protoreflect.FullName]bool{}
	var mu sync.Mutex
	record := func(
		ctx context.Context, method string, request, reply any, conn *grpc.ClientConn, call grpc.UnaryInvoker,
		options ...grpc.CallOption,
	) error {
		err := call(ctx, method, request, reply, conn, options...)
		mu.Lock()
		defer mu.Unlock()
		for _, side := range []any{request, reply} {
			if message, ok := side.(proto.Message); ok && err == nil {
				collect(message.ProtoReflect(), sent)
			}
		}
		return err
	}
	conn, err := grpc.NewClient(address, grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(sdk.ClientPluginContextInterceptor(nil), record))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	resources := resourceplugin.NewClient(conn)
	resources.Announce(resourcev2.FeatureActionPlan, resourcev2.FeatureConnectionAccepted)
	features, err := resources.Features(t.Context())
	require.NoError(t, err)
	// A plugin of a release that does not plan is asked for none.
	if features.Has(resourcev2.FeatureActionPlan) {
		planWithThisSDK(t, resources)
	}
	// A plugin of a release that reads no answer is sent none.
	_, err = resources.StartConnection(resourcev2.WithAcceptedTarget(t.Context(), movedTo), "one")
	require.NoError(t, err)
	route := resourcev2.AccessRoute{Connection: "one"}
	catalog, err := resources.Catalog(t.Context(), resourcev2.CatalogRequest{Route: route})
	require.NoError(t, err)
	require.Len(t, catalog.Types, 1)
	if features.Has(resourcev2.FeatureWrites) {
		head := resourcev2.WriteHead{
			Route: route, RunID: resourcev2.NewRunID(), Verb: resourcev2.VerbCreate,
			Target: resourcev2.TypeActionTarget{
				Provider: "compat", Authority: "h", Type: "thing", Scope: resourcev2.QueryScope{},
			},
		}
		answer, failed := resources.Write(
			resourcev2.WithCatalogRevision(t.Context(), catalog.Revision),
			resourcev2.WriteRequest{WriteHead: head},
		)
		require.NoError(t, failed)
		require.Equal(t, "CONFLICT", answer.Refused.Code)
	}
	_, err = resources.GetActions(resourcev2.WithCatalogRevision(t.Context(), catalog.Revision), route, "thing")
	require.NoError(t, err)
	raw, err := (&networker.Plugin{}).GRPCClient(t.Context(), nil, conn)
	require.NoError(t, err)
	sessions, ok := raw.(*networker.PluginClient)
	require.True(t, ok)
	list, err := sessions.ListPortForwardSessions(&types.PluginContext{RequestID: "compat", Context: t.Context()})
	require.NoError(t, err)
	require.Len(t, list, 1)
	found, err := signalsplugin.NewClient(conn).FindSources(t.Context(),
		signals.FindSourcesRequest{Connection: "one", Deadline: 5 * time.Second})
	require.NoError(t, err)
	return sent, found
}

func collect(message protoreflect.Message, into map[protoreflect.FullName]bool) {
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		into[field.FullName()] = true
		each := func(kind protoreflect.FieldDescriptor, one protoreflect.Value) {
			switch {
			case kind.Message() != nil:
				collect(one.Message(), into)
			case kind.Enum() != nil:
				if number := kind.Enum().Values().ByNumber(one.Enum()); number != nil {
					into[number.FullName()] = true
				}
			}
		}
		switch {
		case field.IsMap():
			value.Map().Range(func(_ protoreflect.MapKey, one protoreflect.Value) bool {
				each(field.MapValue(), one)
				return true
			})
		case field.IsList():
			for i := range value.List().Len() {
				each(field, value.List().Get(i))
			}
		default:
			each(field, value)
		}
		return true
	})
}
