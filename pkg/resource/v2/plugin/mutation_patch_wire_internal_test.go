package plugin

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// patchPluginCalls records what a plugin's three handlers were asked: writes are the calls of Mutate, patches those
// of MutatePatch and dryRuns those of MutateDryRun.
type patchPluginCalls struct {
	writes  atomic.Int32
	patches atomic.Int32
	dryRuns atomic.Int32
	seen    atomic.Pointer[resourcev2.MutationRequest]
	// conflict, when set, is what MutatePatch answers.
	conflict error
}

func patchValue(n string) *resourcev2.Value { return &resourcev2.Value{Kind: "int64", Int: n} }

// patchPluginRequest changes one field from 2 to 3.
func patchPluginRequest(dryRun bool) resourcev2.MutationRequest {
	request := dryRunRequest(dryRun)
	request.Input = resourcev2.Value{}
	request.Patch = []resourcev2.FieldChange{{
		Path: resourcev2.FieldPath{"spec", "replicas"}, Value: patchValue("3"), Expected: patchValue("2"),
	}}
	return request
}

func patchCapability(dryRun bool) resourcev2.Capability {
	return resourcev2.Capability{
		Operation: resourcev2.OperationMutationUpdate, Scope: resourcev2.QueryScope{}, Patch: true, DryRun: dryRun,
	}
}

// patchPlugin serves one type with the capabilities given, on this SDK.
func patchPlugin(
	t *testing.T, calls *patchPluginCalls, capabilities ...resourcev2.Capability,
) *resourcev2.Controller[string] {
	t.Helper()
	controller, err := resourcev2.NewController(resourcev2.Config[string]{
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			return dryRunCatalog(capabilities...), nil
		},
		Registrations: []resourcev2.Registration[string]{{
			Type: "opaque/type",
			Mutate: func(_ context.Context, _ *string, request resourcev2.MutationRequest) (resourcev2.Record, error) {
				calls.writes.Add(1)
				return storedRecord(request.DryRun), nil
			},
			MutateDryRun: func(_ context.Context, _ *string, request resourcev2.MutationRequest) (resourcev2.Record, error) {
				calls.dryRuns.Add(1)
				calls.seen.Store(&request)
				return storedRecord(true), nil
			},
			MutatePatch: func(_ context.Context, _ *string, request resourcev2.MutationRequest) (resourcev2.Record, error) {
				calls.patches.Add(1)
				calls.seen.Store(&request)
				if calls.conflict != nil {
					return resourcev2.Record{}, calls.conflict
				}
				return storedRecord(false), nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close() })
	return controller
}

func (c *patchPluginCalls) require(t *testing.T, writes, patches, dryRuns int32) {
	t.Helper()
	if c.writes.Load() != writes || c.patches.Load() != patches || c.dryRuns.Load() != dryRuns {
		t.Fatalf("the provider saw %d writes, %d patches and %d dry runs; want %d, %d and %d",
			c.writes.Load(), c.patches.Load(), c.dryRuns.Load(), writes, patches, dryRuns)
	}
}

func TestAFieldPatchReachesTheProviderAndItsAnswerComesBack(t *testing.T) {
	calls := &patchPluginCalls{}
	client := NewClient(pipe(t, serverOf(patchPlugin(t, calls, patchCapability(true)))))
	ctx := acceptedCatalogContext(context.Background(), t, client, testGet().Route)

	if _, err := client.MutatePatch(ctx, patchPluginRequest(false)); err != nil {
		t.Fatal(err)
	}
	calls.require(t, 0, 1, 0)
	seen := calls.seen.Load()
	if len(seen.Patch) != 1 || seen.Patch[0].Value.Int != "3" || seen.Patch[0].Expected == nil ||
		seen.Patch[0].Expected.Int != "2" || !slices.Equal(seen.Patch[0].Path, []string{"spec", "replicas"}) ||
		seen.DryRun || seen.Input.Kind != "" {
		t.Fatalf("the provider saw %+v", seen)
	}

	// A patch with a dry run is a dry run of the patch: MutateDryRun, never a write.
	got, err := client.MutateDryRun(ctx, patchPluginRequest(true))
	if err != nil || !got.Body.Map["dry"].Bool {
		t.Fatalf("a dry run of a patch: %v, %+v", err, got.Body)
	}
	calls.require(t, 0, 1, 1)
	if seen = calls.seen.Load(); !seen.DryRun || len(seen.Patch) != 1 {
		t.Fatalf("the dry run lane saw %+v", seen)
	}

	// Each lane takes its own request.
	if _, err = client.Mutate(ctx, patchPluginRequest(false)); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("Mutate took a patch: %v", err)
	}
	if _, err = client.MutatePatch(ctx, dryRunRequest(false)); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("MutatePatch took a whole object: %v", err)
	}
	if _, err = client.MutatePatch(ctx, patchPluginRequest(true)); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("MutatePatch took a dry run: %v", err)
	}
	calls.require(t, 0, 1, 1)
	if _, err = client.Mutate(ctx, dryRunRequest(false)); err != nil {
		t.Fatal(err)
	}
	calls.require(t, 1, 1, 1)
}

// patchlessPlugin is the worst case of a plugin that predates the patch: it reads the wire loosely, ignores a
// field it does not know and performs the update it is sent. It is not SDK v0.58.0, whose strict codec refuses an
// unknown field (see beforeFieldPatch); it is the counter that proves no patch is ever sent to a plugin that does
// not state the trait. traits is what it states, flagged whether its catalog declares a patch, and dryRun whether
// it declares a dry run too.
type patchlessPlugin struct {
	resourcepb.UnimplementedResourceProviderServer

	traits  []string
	flagged bool
	dryRun  bool
	writes  atomic.Int32
}

func (s *patchlessPlugin) Call(_ context.Context, in *resourcepb.Request) (*resourcepb.Response, error) {
	switch {
	case in.GetFeatures() != nil:
		return &resourcepb.Response{
			Version: contract.ResourceWire,
			Result:  &resourcepb.Response_Features{Features: &resourcepb.FeatureSet{Traits: s.traits}},
		}, nil
	case in.GetCatalogRequest() != nil:
		p, err := resourcev2.ToProtoCatalog(dryRunCatalog(updateCapability(false)))
		if err != nil {
			return nil, err
		}
		for _, capability := range p.GetTypes()[0].GetCapabilities() {
			capability.Patch = s.flagged
			capability.DryRun = s.dryRun
		}
		return &resourcepb.Response{Version: contract.ResourceWire, Result: &resourcepb.Response_Catalog{Catalog: p}}, nil
	case in.GetMutate() != nil:
		s.writes.Add(1) // An old SDK has no patch: every Mutate it is sent is a write.
		p, err := resourcev2.ToProtoRecord(storedRecord(false))
		if err != nil {
			return nil, err
		}
		return &resourcepb.Response{Version: contract.ResourceWire, Result: &resourcepb.Response_Record{Record: p}}, nil
	default:
		return nil, unsupported("not served by the fixture")
	}
}

func patchlessClient(t *testing.T, plugin *patchlessPlugin) *Client {
	t.Helper()
	s := grpc.NewServer()
	resourcepb.RegisterResourceProviderServer(s, plugin)
	return NewClient(pipe(t, s))
}

// The rule of the feature: a patch is sent only to a plugin that declared it. A plugin on an older SDK refuses the
// field, or reads an update with no input as a write of nothing, so no way of asking may put one on the wire for it.
func TestAPluginThatDeclaredNoPatchIsNeverSentOne(t *testing.T) {
	patchTrait, dryRunTrait := string(resourcev2.FeatureMutationPatch), string(resourcev2.FeatureMutationDryRun)
	for _, tc := range []struct {
		name   string
		plugin *patchlessPlugin
		dryRun bool
	}{
		{"an old plugin: no trait, no flag", &patchlessPlugin{traits: []string{}}, false},
		{"a plugin that states the trait and declares no flag", &patchlessPlugin{traits: []string{patchTrait}}, false},
		{"a plugin that sends the flag and states no trait", &patchlessPlugin{traits: []string{}, flagged: true}, false},
		{
			"a plugin that states the dry run trait and not the patch trait",
			&patchlessPlugin{traits: []string{dryRunTrait}, flagged: true, dryRun: true}, true,
		},
		{
			"a plugin that states the patch trait and declares no dry run of it",
			&patchlessPlugin{traits: []string{patchTrait, dryRunTrait}, flagged: true}, true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := patchlessClient(t, tc.plugin)
			ctx := resourcev2.WithCatalogRevision(context.Background(), "dry-1")
			var err error
			if tc.dryRun {
				_, err = client.MutateDryRun(ctx, patchPluginRequest(true))
			} else {
				_, err = client.MutatePatch(ctx, patchPluginRequest(false))
			}
			if resourcev2.ErrorCode(err) == "" {
				t.Fatalf("a patch to a plugin that declared none was answered: %v", err)
			}
			if tc.plugin.writes.Load() != 0 {
				t.Fatalf("%d Mutate requests reached a plugin that declared no patch", tc.plugin.writes.Load())
			}
		})
	}

	// The same plugin takes an ordinary update, so the fixture does write when it is asked to.
	plugin := &patchlessPlugin{traits: []string{}}
	client := patchlessClient(t, plugin)
	ctx := acceptedCatalogContext(context.Background(), t, client, testGet().Route)
	if _, err := client.Mutate(ctx, dryRunRequest(false)); err != nil {
		t.Fatal(err)
	}
	if plugin.writes.Load() != 1 {
		t.Fatalf("the fixture wrote %d times for a plain update, want 1", plugin.writes.Load())
	}
}

// A plugin that does not state the trait is refused before anything else: the refusal is the trait's, not the
// catalog's, so it holds for a catalog that declares everything else.
func TestAPatchForAPluginWithoutTheTraitIsRefusedBeforeAdmission(t *testing.T) {
	plugin := &patchlessPlugin{traits: []string{}}
	client := patchlessClient(t, plugin)
	_, err := client.MutatePatch(context.Background(), patchPluginRequest(false)) // No catalog revision either.
	if resourcev2.ErrorCode(err) != "UNSUPPORTED" || !strings.Contains(err.Error(), "mutation patch unsupported") {
		t.Fatalf("got %v, want the trait's UNSUPPORTED", err)
	}
	if plugin.writes.Load() != 0 {
		t.Fatal("a Mutate request was sent")
	}
}

// A plugin states the trait, and sends the capability flag, only to a host that announced the trait: a host that
// predates it would refuse the plugin's trait list and its catalog.
func TestMutationPatchIsStatedAndDeclaredOnlyToAHostThatAnnouncesIt(t *testing.T) {
	hosts := []announcingHost{
		{"a host that announces nothing", nil, false},
		{"a host that announces an empty list", []string{""}, false},
		{"a host of SDK v0.58", []string{v058Announces}, false},
		{"a host that announces the dry run only", []string{mutationDryRunAnnounces}, false},
		{"a host that announces it", []string{"mutationPatch"}, true},
		{"a host that announces it among others", []string{"pointReads, mutationPatch"}, true},
		{"a host that announces it on a second header", []string{"pointReads", "mutationPatch"}, true},
		{"this SDK's client", []string{thisSDKAnnounces}, true},
	}
	calls := &patchPluginCalls{}
	conn := pipe(t, serverOf(patchPlugin(t, calls, patchCapability(true))))
	for _, host := range hosts {
		told := rawFeatures(t, conn, host.announced...)
		if got := slices.Contains(told, resourcev2.FeatureMutationPatch); got != host.asked {
			t.Errorf("%s was told %v: stated = %v", host.name, told, got)
		}
		if err := resourcev2.ValidateFeatures(resourcev2.FeatureSet{Traits: told}); err != nil {
			t.Errorf("%s was told a list ValidateFeatures refuses: %v", host.name, err)
		}
		if got := rawCatalogCapability(t, conn, host.announced...).GetPatch(); got != host.asked {
			t.Errorf("%s was sent patch = %v in the catalog", host.name, got)
		}
	}
	client := NewClient(conn)
	features, err := client.Features(t.Context())
	if err != nil || !features.Has(resourcev2.FeatureMutationPatch) {
		t.Fatalf("this SDK's client was told %v, %v", features.Traits, err)
	}
	catalog, err := client.Catalog(t.Context(), resourcev2.CatalogRequest{Route: testGet().Route})
	if err != nil || !catalog.Types[0].Capabilities[0].Patch {
		t.Fatalf("this SDK's client lost the flag: %+v, %v", catalog, err)
	}
}

// rawCatalogCapability returns the first capability of the catalog for a host that announced the traits given.
func rawCatalogCapability(t *testing.T, conn grpc.ClientConnInterface, announced ...string) *resourcepb.Capability {
	t.Helper()
	ctx := context.Background()
	for _, value := range announced {
		ctx = metadata.AppendToOutgoingContext(ctx, featureExtensionsMetadata, value)
	}
	var out resourcepb.Response
	err := conn.Invoke(ctx, resourcepb.ResourceProvider_Call_FullMethodName, &resourcepb.Request{
		Version: contract.ResourceWire,
		Operation: &resourcepb.Request_CatalogRequest{CatalogRequest: &resourcepb.CatalogRequest{
			Route: &resourcepb.AccessRoute{Connection: testGet().Route.Connection},
		}},
	}, &out)
	if err != nil {
		t.Fatal(err)
	}
	return out.GetCatalog().GetTypes()[0].GetCapabilities()[0]
}

func TestTheClientAnnouncesMutationPatch(t *testing.T) {
	md, _ := metadata.FromOutgoingContext(announceFeatureExtensions(context.Background()))
	values := md.Get(featureExtensionsMetadata)
	if len(values) != 1 || !slices.Contains(strings.Split(values[0], ","), string(resourcev2.FeatureMutationPatch)) {
		t.Fatalf("the client announced %v", values)
	}
	if len(values[0]) > maxFeatureExtensionsBytes {
		t.Fatalf("the announcement is %d bytes, over the %d a plugin reads", len(values[0]), maxFeatureExtensionsBytes)
	}
	if values[0] != thisSDKAnnounces {
		t.Fatalf("the client announced %q, the fixture says %q", values[0], thisSDKAnnounces)
	}
	if slices.Contains(baselineFeatures, resourcev2.FeatureMutationPatch) {
		t.Fatal("the frozen baseline holds mutationPatch: a host that predates it would refuse its plugin")
	}
}

// A plugin on this SDK refuses a patch itself, before its provider: from a host that did not announce the trait,
// and for a capability that does not declare it. A dry run of a patch needs both traits and a capability with both
// flags.
func TestThePluginServerRefusesAnUndeclaredPatchBeforeItsProvider(t *testing.T) {
	const patchOnly = v058Announces + ",mutationPatch"
	for _, tc := range []struct {
		name       string
		capability resourcev2.Capability
		dryRun     bool
		announced  string
		want       string
	}{
		{"a host that did not announce the trait", patchCapability(false), false, "", "UNSUPPORTED"},
		{"a host of SDK v0.58", patchCapability(false), false, v058Announces, "UNSUPPORTED"},
		{"a host that announces the dry run only", patchCapability(false), false, mutationDryRunAnnounces, "UNSUPPORTED"},
		{"a capability that does not declare it", updateCapability(true), false, thisSDKAnnounces, "UNSUPPORTED"},
		{"a declared capability and a host that announced", patchCapability(false), false, thisSDKAnnounces, ""},
		{"a dry run of a patch, a host that announces only the patch", patchCapability(true), true, patchOnly, "UNSUPPORTED"},
		{
			"a dry run of a patch, a host that announces only the dry run",
			patchCapability(true), true, mutationDryRunAnnounces, "UNSUPPORTED",
		},
		{
			"a dry run of a patch, a capability with the patch only",
			patchCapability(false), true, thisSDKAnnounces, "UNSUPPORTED",
		},
		{
			"a dry run of a patch, a capability with the dry run only",
			updateCapability(true), true, thisSDKAnnounces, "UNSUPPORTED",
		},
		{"a dry run of a patch, both declared and announced", patchCapability(true), true, thisSDKAnnounces, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := &patchPluginCalls{}
			conn := pipe(t, serverOf(patchPlugin(t, calls, tc.capability)))
			ctx := acceptedWireContext(context.Background(), t, NewClient(conn), testGet().Route)
			err := rawMutate(ctx, t, conn, patchPluginRequest(tc.dryRun), tc.announced)
			if got := resourcev2.ErrorCode(err); got != tc.want {
				t.Fatalf("got %q (%v), want %q", got, err, tc.want)
			}
			wantPatches, wantDryRuns := int32(0), int32(0)
			switch {
			case tc.want != "":
			case tc.dryRun:
				wantDryRuns = 1
			default:
				wantPatches = 1
			}
			calls.require(t, 0, wantPatches, wantDryRuns)
		})
	}
}

// A host that predates the patch gets the catalog it can admit, and no way to ask for one.
func TestAHostThatPredatesMutationPatchIsSentNeitherTheFlagNorTheTrait(t *testing.T) {
	calls := &patchPluginCalls{}
	server := grpc.NewServer(withoutAnnounced(resourcev2.FeatureMutationPatch)...)
	RegisterServer(server, patchPlugin(t, calls, patchCapability(true)))
	client := NewClient(pipe(t, server))
	catalog, err := client.Catalog(t.Context(), resourcev2.CatalogRequest{Route: testGet().Route})
	if err != nil {
		t.Fatal(err)
	}
	if catalog.Types[0].Capabilities[0].Patch || !catalog.Types[0].Capabilities[0].DryRun {
		t.Fatalf("the host was sent %+v", catalog.Types[0].Capabilities[0])
	}
	features, err := client.Features(t.Context())
	if err != nil || features.Has(resourcev2.FeatureMutationPatch) || !features.Has(resourcev2.FeatureMutationDryRun) {
		t.Fatalf("a host that predates the patch was told %v, %v", features.Traits, err)
	}
	ctx := acceptedCatalogContext(context.Background(), t, client, testGet().Route)
	if _, err = client.MutatePatch(ctx, patchPluginRequest(false)); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("patch: %v", err)
	}
	if _, err = client.MutateDryRun(ctx, patchPluginRequest(true)); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("dry run of a patch: %v", err)
	}
	calls.require(t, 0, 0, 0)
	if _, err = client.Mutate(ctx, dryRunRequest(false)); err != nil {
		t.Fatalf("a plain update: %v", err)
	}
	calls.require(t, 1, 0, 0)
}

// writeOnlyPlugin is a direct provider on this SDK that implements Mutate and no patch handler. It lists the
// patch trait and declares the flag anyway: a catalog that wrongly claims support.
type writeOnlyPlugin struct {
	writes atomic.Int32
}

func (p *writeOnlyPlugin) Catalog(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	return dryRunCatalog(patchCapability(false)), nil
}

func (p *writeOnlyPlugin) Features(context.Context) (resourcev2.FeatureSet, error) {
	return resourcev2.FeatureSet{Traits: []resourcev2.Feature{resourcev2.FeatureMutationPatch}}, nil
}

func (p *writeOnlyPlugin) Mutate(context.Context, resourcev2.MutationRequest) (resourcev2.Record, error) {
	p.writes.Add(1)
	return storedRecord(false), nil
}

// The server never calls Mutate for a patch. A provider that implements only Mutate and claims a patch in its
// catalog has its catalog refused, and a patch sent to it anyway is refused before its handler.
func TestTheServerNeverCallsMutateForAPatch(t *testing.T) {
	plugin := &writeOnlyPlugin{}
	conn := pipe(t, serverOf(plugin))
	client := NewClient(conn)
	_, err := client.Catalog(t.Context(), resourcev2.CatalogRequest{Route: testGet().Route})
	if resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("the catalog was answered %v", err)
	}
	ctx, err := outgoingSession(resourcev2.WithCatalogRevision(context.Background(), "dry-1"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dryRun := range []bool{false, true} {
		if err = rawMutate(ctx, t, conn, patchPluginRequest(dryRun), thisSDKAnnounces); resourcev2.ErrorCode(err) == "" {
			t.Fatalf("dry run = %v: a patch was answered by a provider with no patch handler", dryRun)
		}
	}
	if plugin.writes.Load() != 0 {
		t.Fatalf("Mutate was called %d times for a patch", plugin.writes.Load())
	}
}

// A provider's CONFLICT that names the places that changed reaches the host with its field map intact.
func TestAConflictOfAPatchNamesItsFieldsToTheClient(t *testing.T) {
	path := resourcev2.FieldPath{"metadata", "labels", "app/tier"}
	want := map[string]string{
		path.Pointer(): "The value changed since it was read.",
		resourcev2.FieldPath{"spec", "replicas"}.Pointer(): "The value changed since it was read.",
	}
	calls := &patchPluginCalls{conflict: &resourcev2.ResourceOperationError{
		Code: "CONFLICT", Message: "The object changed.", Fields: want,
	}}
	client := NewClient(pipe(t, serverOf(patchPlugin(t, calls, patchCapability(false)))))
	ctx := acceptedCatalogContext(context.Background(), t, client, testGet().Route)
	_, err := client.MutatePatch(ctx, patchPluginRequest(false))
	var typed *resourcev2.ResourceOperationError
	if !errors.As(err, &typed) {
		t.Fatalf("got %v", err)
	}
	if typed.Code != "CONFLICT" || !maps.Equal(typed.Fields, want) {
		t.Fatalf("the conflict arrived as %+v", typed)
	}
	if want := "/metadata/labels/app~1tier"; path.Pointer() != want {
		t.Fatalf("the pointer of %q is %q, want %q", []string(path), path.Pointer(), want)
	}
	calls.require(t, 0, 1, 0)
}

// beforeFieldPatch is the schema of SDK v0.58.0 for what a patch touches: the current domain schema without
// Capability.dry_run and Capability.patch and without MutationInput.dry_run and MutationInput.patch, rebuilt in a
// private registry so it can live beside the current one under the same names. Its strict decoder refuses a field it
// does not know. It returns the Request and Response messages.
func beforeFieldPatch(t *testing.T) (protoreflect.MessageDescriptor, protoreflect.MessageDescriptor) {
	t.Helper()
	fdp := protodesc.ToFileDescriptorProto(resourcepb.File_proto_resource_v2_domain_proto)
	removed := map[string][]int32{"Capability": {4, 5}, "MutationInput": {6, 7}}
	for _, message := range fdp.GetMessageType() {
		numbers, ok := removed[message.GetName()]
		if !ok {
			continue
		}
		before := len(message.GetField())
		message.Field = slices.DeleteFunc(message.GetField(), func(field *descriptorpb.FieldDescriptorProto) bool {
			return slices.Contains(numbers, field.GetNumber())
		})
		if len(message.GetField()) != before-len(numbers) {
			t.Fatalf("%s has no fields %v to remove", message.GetName(), numbers)
		}
		delete(removed, message.GetName())
	}
	if len(removed) != 0 {
		t.Fatalf("the schema before patches still has %v", removed)
	}
	file, err := protodesc.NewFile(fdp, new(protoregistry.Files))
	if err != nil {
		t.Fatal(err)
	}
	return file.Messages().ByName("Request"), file.Messages().ByName("Response")
}

// A host built on SDK v0.58.0 rejects any field it does not know, and one that fails to validate a plugin's
// catalog does not start the plugin. Whatever the plugin declares, such a host is sent a catalog it admits.
func TestAHostThatPredatesMutationPatchAdmitsWhatAPluginSends(t *testing.T) {
	_, old := beforeFieldPatch(t)
	s := &server{impl: patchPlugin(t, &patchPluginCalls{}, patchCapability(false))}
	admit := func(announced ...string) error {
		out, err := s.Call(announcing(announced...), environmentCatalogRequest())
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := proto.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return ValidateWire(encoded, old)
	}
	if err := admit("mutationPatch"); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("the old reader no longer refuses the flag, so this proves nothing: %v", err)
	}
	for _, announced := range [][]string{nil, {v058Announces}, {mutationDryRunAnnounces}} {
		if err := admit(announced...); err != nil {
			t.Fatalf("a host built before patches refuses the catalog it is sent (announced %v): %v", announced, err)
		}
	}
}

func patchFrame(t *testing.T, input *resourcepb.MutationInput) []byte {
	t.Helper()
	encoded, err := proto.Marshal(&resourcepb.Request{
		Version: contract.ResourceWire, Operation: &resourcepb.Request_Mutate{Mutate: input},
	})
	if err != nil {
		t.Fatal(err)
	}
	return encoded
}

func patchInput(t *testing.T) *resourcepb.MutationInput {
	t.Helper()
	input, err := resourcev2.ToProtoMutationRequest(patchPluginRequest(false))
	if err != nil {
		t.Fatal(err)
	}
	return input
}

func requestDescriptor() protoreflect.MessageDescriptor {
	return (&resourcepb.Request{}).ProtoReflect().Descriptor()
}

// A plugin built on SDK v0.58.0 admits every update a host built on this SDK sends without a patch, and refuses
// one that carries it: it does not ignore the field.
func TestAPluginThatPredatesMutationPatchAdmitsAnOrdinaryUpdateAndRefusesAPatch(t *testing.T) {
	old, _ := beforeFieldPatch(t)
	ordinary, err := resourcev2.ToProtoMutationRequest(dryRunRequest(false))
	if err != nil {
		t.Fatal(err)
	}
	if err = ValidateWire(patchFrame(t, ordinary), old); err != nil {
		t.Fatalf("a plugin built before patches refuses an ordinary update: %v", err)
	}
	if err = ValidateWire(patchFrame(t, patchInput(t)), old); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("a plugin built before patches admits a patch: %v", err)
	}
	if err = ValidateWire(patchFrame(t, patchInput(t)), requestDescriptor()); err != nil {
		t.Fatalf("this SDK refuses its own patch: %v", err)
	}
}

// A patch is bounded on the raw bytes, before the generated decoder builds a list, a path or a value of it.
func TestAFieldPatchIsBoundedOnTheWire(t *testing.T) {
	change := func(segments []string, value *resourcepb.Value) *resourcepb.FieldChange {
		return &resourcepb.FieldChange{Path: &resourcepb.FieldPath{Segments: segments}, Value: value}
	}
	text := func(n int) *resourcepb.Value {
		return &resourcepb.Value{Selection: &resourcepb.Value_StringValue{StringValue: strings.Repeat("v", n)}}
	}
	crowd := func(n int) []*resourcepb.FieldChange {
		changes := make([]*resourcepb.FieldChange, n)
		for i := range changes {
			changes[i] = &resourcepb.FieldChange{Remove: true}
		}
		return changes
	}
	input := func(patch []*resourcepb.FieldChange) *resourcepb.MutationInput {
		in := patchInput(t)
		in.Patch = patch
		return in
	}
	both := patchInput(t)
	both.Input = &resourcepb.Value{Selection: &resourcepb.Value_NullValue{NullValue: &resourcepb.NullValue{}}}
	one := func(segments []string, value *resourcepb.Value) *resourcepb.MutationInput {
		return input([]*resourcepb.FieldChange{change(segments, value)})
	}
	key := func(n int) []string { return []string{strings.Repeat("k", n)} }
	limit := resourcev2.MaxPatchBytes
	third := limit/3 + 1
	for name, tc := range map[string]struct {
		in   *resourcepb.MutationInput
		want string
	}{
		"256 changes":                 {input(crowd(resourcev2.MaxPatchChanges)), ""},
		"257 changes":                 {input(crowd(resourcev2.MaxPatchChanges + 1)), "RESOURCE_LIMIT"},
		"an input beside the patch":   {both, "INVALID_REQUEST"},
		"a path of 16 segments":       {one(slices.Repeat([]string{"k"}, 16), text(1)), ""},
		"a path of 17 segments":       {one(slices.Repeat([]string{"k"}, 17), text(1)), "RESOURCE_LIMIT"},
		"a segment of 256 bytes":      {one(key(256), text(1)), ""},
		"a segment of 257 bytes":      {one(key(257), text(1)), "RESOURCE_LIMIT"},
		"one value over the limit":    {one([]string{"a"}, text(limit)), "RESOURCE_LIMIT"},
		"values that add up to limit": {input(sized(change, text, third)), "RESOURCE_LIMIT"},
	} {
		err := ValidateWire(patchFrame(t, tc.in), requestDescriptor())
		if got := resourcev2.ErrorCode(err); tc.want == "" && err != nil || tc.want != "" && got != tc.want {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// The wire counts the bytes of a patch as ValidateMutationRequest does: the bytes of the segments and the encoded
// bytes of the values, with no allowance for the tags around them. A patch is refused on the wire exactly when it is
// refused by the domain, at the byte, for a value of every shape the count reads.
func TestThePatchByteLimitIsTheSameOnTheWireAndInTheDomain(t *testing.T) {
	shapes := map[string]func(n int) resourcev2.Value{
		"a string": func(n int) resourcev2.Value { return resourcev2.Value{Kind: "string", String: strings.Repeat("v", n)} },
		"a map": func(n int) resourcev2.Value {
			return resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{
				"key": {Kind: "string", String: strings.Repeat("v", n)},
			}}
		},
		"a list": func(n int) resourcev2.Value {
			return resourcev2.Value{Kind: "list", List: []resourcev2.Value{{Kind: "string", String: strings.Repeat("v", n)}}}
		},
	}
	for name, shape := range shapes {
		accepted, refused := 0, 0
		for n := resourcev2.MaxPatchBytes - 64; n <= resourcev2.MaxPatchBytes; n++ {
			request := patchPluginRequest(false)
			value, expected := shape(n), resourcev2.Value{Kind: "null"}
			request.Patch = []resourcev2.FieldChange{{Path: resourcev2.FieldPath{"a"}, Value: &value, Expected: &expected}}
			domain := resourcev2.ValidateMutationRequest(request)
			// The input is built by hand: a request over the limit is not encodable, and the wire must refuse it too.
			input := patchInput(t)
			input.Patch = []*resourcepb.FieldChange{{
				Path:     &resourcepb.FieldPath{Segments: []string{"a"}},
				Value:    protoValue(value),
				Expected: protoValue(expected),
			}}
			wire := ValidateWire(patchFrame(t, input), requestDescriptor())
			if (domain == nil) != (wire == nil) {
				t.Fatalf("%s of %d bytes: the domain says %v and the wire says %v", name, n, domain, wire)
			}
			if domain == nil {
				accepted++
			} else {
				refused++
			}
		}
		if accepted == 0 || refused == 0 {
			t.Fatalf("%s: the scan crosses no limit (%d accepted, %d refused)", name, accepted, refused)
		}
	}
}

// protoValue is the wire form of the values these tests use: a string, a null, a list and a map.
func protoValue(v resourcev2.Value) *resourcepb.Value {
	switch v.Kind {
	case "string":
		return &resourcepb.Value{Selection: &resourcepb.Value_StringValue{StringValue: v.String}}
	case "list":
		list := &resourcepb.ListValue{}
		for _, member := range v.List {
			list.Values = append(list.Values, protoValue(member))
		}
		return &resourcepb.Value{Selection: &resourcepb.Value_ListValue{ListValue: list}}
	case "map":
		members := &resourcepb.MapValue{}
		for key, member := range v.Map {
			members.Entries = append(members.Entries, &resourcepb.ValueEntry{Key: key, Value: protoValue(member)})
		}
		return &resourcepb.Value{Selection: &resourcepb.Value_MapValue{MapValue: members}}
	}
	return &resourcepb.Value{Selection: &resourcepb.Value_NullValue{NullValue: &resourcepb.NullValue{}}}
}

// A host that built a patch the SDK admits is never refused by a plugin on this SDK for what the wire adds around
// it: 256 changes of the longest paths and a value each, at the limit of the bytes.
func TestAPatchAtTheLimitOfEveryBoundCrossesTheWire(t *testing.T) {
	request := patchPluginRequest(false)
	segment := strings.Repeat("k", resourcev2.MaxFieldPathSegmentBytes)
	request.Patch = make([]resourcev2.FieldChange, resourcev2.MaxPatchChanges)
	for i := range request.Patch {
		path := make(resourcev2.FieldPath, resourcev2.MaxFieldPathSegments)
		for j := range path {
			path[j] = segment[:len(segment)-4] + strings.Repeat("a", 3) + string(rune('a'+j))
		}
		path[0] = path[0][:len(path[0])-1] + string(rune('a'+i%26))
		path[1] = path[1][:len(path[1])-1] + string(rune('a'+i/26%26))
		request.Patch[i] = resourcev2.FieldChange{Path: path, Remove: true}
	}
	if err := resourcev2.ValidateMutationRequest(request); err != nil {
		// 256 changes of 16 segments of 256 bytes are over the byte limit: shorten until they fit.
		if resourcev2.ErrorCode(err) != "RESOURCE_LIMIT" {
			t.Fatal(err)
		}
		for i := range request.Patch {
			for j := range request.Patch[i].Path {
				request.Patch[i].Path[j] = request.Patch[i].Path[j][:200]
			}
		}
	}
	input, err := resourcev2.ToProtoMutationRequest(request)
	if err != nil {
		t.Fatalf("the domain admits what it cannot encode: %v", err)
	}
	if err = ValidateWire(patchFrame(t, input), requestDescriptor()); err != nil {
		t.Fatalf("the wire refuses a patch the domain admits: %v", err)
	}
}

// longDescriptionPlugin serves a catalog that SDK v0.58.0 admits and an author of this SDK would not: a type whose
// description runs past the limit that authors hold. It writes whatever it is asked to.
type longDescriptionPlugin struct {
	resourcepb.UnimplementedResourceProviderServer

	writes atomic.Int32
}

func (s *longDescriptionPlugin) Call(_ context.Context, in *resourcepb.Request) (*resourcepb.Response, error) {
	switch {
	case in.GetFeatures() != nil:
		return &resourcepb.Response{
			Version: contract.ResourceWire,
			Result:  &resourcepb.Response_Features{Features: &resourcepb.FeatureSet{Traits: []string{}}},
		}, nil
	case in.GetCatalogRequest() != nil:
		catalog := dryRunCatalog(updateCapability(false))
		catalog.Types[0].Description = strings.Repeat("A long description of a type. ", 100)
		p, err := resourcev2.ToProtoCatalog(catalog)
		if err != nil {
			return nil, err
		}
		return &resourcepb.Response{Version: contract.ResourceWire, Result: &resourcepb.Response_Catalog{Catalog: p}}, nil
	case in.GetMutate() != nil:
		s.writes.Add(1)
		p, err := resourcev2.ToProtoRecord(storedRecord(false))
		if err != nil {
			return nil, err
		}
		return &resourcepb.Response{Version: contract.ResourceWire, Result: &resourcepb.Response_Record{Record: p}}, nil
	default:
		return nil, unsupported("not served by the fixture")
	}
}

// The rules of an author are the author's: a host that admits an operation on the catalog of an installed plugin
// holds it to what a consumer admits. A plugin built before an author rule existed must keep every ordinary
// mutation it had.
func TestAnOrdinaryMutationOnACatalogThatOnlyAnAuthorWouldRefuseIsAdmitted(t *testing.T) {
	plugin := &longDescriptionPlugin{}
	s := grpc.NewServer()
	resourcepb.RegisterResourceProviderServer(s, plugin)
	client := NewClient(pipe(t, s))
	catalog, err := client.Catalog(t.Context(), resourcev2.CatalogRequest{Route: testGet().Route})
	if err != nil {
		t.Fatalf("a consumer refuses the catalog: %v", err)
	}
	if authored := resourcev2.ValidateAuthoredCatalog(catalog); authored == nil {
		t.Fatal("the fixture does not break a rule of authors, so this proves nothing")
	}
	ctx := acceptedCatalogContext(context.Background(), t, client, testGet().Route)
	if _, err = client.Mutate(ctx, dryRunRequest(false)); err != nil {
		t.Fatalf("an ordinary update was refused: %v", err)
	}
	if plugin.writes.Load() != 1 {
		t.Fatalf("the plugin saw %d writes, want 1", plugin.writes.Load())
	}
}

// The wire says what the domain says of a request with an input and a patch, and ConflictFields builds a map that is
// within the bounds the transport holds.
func TestTheWireAndTheDomainShareTheSentencesAndBoundsOfAPatch(t *testing.T) {
	both := patchPluginRequest(false)
	both.Input = resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}}
	var domain *resourcev2.ResourceOperationError
	if !errors.As(resourcev2.ValidateMutationRequest(both), &domain) {
		t.Fatal("a request with an input and a patch was accepted")
	}
	input := patchInput(t)
	input.Input = &resourcepb.Value{Selection: &resourcepb.Value_NullValue{NullValue: &resourcepb.NullValue{}}}
	var wire *resourcev2.ResourceOperationError
	if !errors.As(ValidateWire(patchFrame(t, input), requestDescriptor()), &wire) || wire.Message != domain.Message {
		t.Fatalf("the wire says %v and the domain says %q", wire, domain.Message)
	}
	if resourcev2.MaxConflictFields != MaxErrorFields || resourcev2.MaxConflictKeyBytes != MaxErrorFieldKeyBytes ||
		resourcev2.MaxConflictSentenceLen != MaxErrorFieldValueBytes {
		t.Fatal("ConflictFields holds bounds other than the transport's")
	}
}

// sized is three changes whose values are each size bytes: none is over the limit and all three are.
func sized(
	change func([]string, *resourcepb.Value) *resourcepb.FieldChange,
	text func(int) *resourcepb.Value,
	size int,
) []*resourcepb.FieldChange {
	return []*resourcepb.FieldChange{
		change([]string{"a"}, text(size)), change([]string{"b"}, text(size)), change([]string{"c"}, text(size)),
	}
}
