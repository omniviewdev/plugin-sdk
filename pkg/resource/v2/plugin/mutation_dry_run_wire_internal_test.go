package plugin

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// dryRunPluginCalls records what a plugin's two handlers were asked: writes are the calls of Mutate, and dryRuns
// those of MutateDryRun.
type dryRunPluginCalls struct {
	writes  atomic.Int32
	dryRuns atomic.Int32
}

func dryRunRequest(dryRun bool) resourcev2.MutationRequest {
	return resourcev2.MutationRequest{
		Route:     testGet().Route,
		Reference: testGet().Reference,
		Operation: "update",
		Input:     resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}},
		DryRun:    dryRun,
	}
}

func dryRunCatalog(capabilities ...resourcev2.Capability) resourcev2.Catalog {
	return resourcev2.Catalog{
		Provider: "test", Revision: "dry-1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		Types: []resourcev2.ResourceType{{
			Type:               "opaque/type",
			IdentityDimensions: []resourcev2.Dimension{},
			QueryDimensions:    []resourcev2.Dimension{},
			Representations:    []resourcev2.Representation{testRepresentation()},
			Capabilities:       capabilities,
		}},
	}
}

// storedRecord is what the write would store: it says in its body whether it was asked as a dry run.
func storedRecord(dryRun bool) resourcev2.Record {
	return resourcev2.Record{
		Reference:      testGet().Reference,
		Body:           resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{"dry": {Kind: "bool", Bool: dryRun}}},
		Representation: testRepresentation(),
		Coverage:       resourcev2.Coverage{Kind: "complete", Paths: []string{}},
	}
}

// dryRunPlugin serves one type with the capabilities given, on this SDK.
func dryRunPlugin(
	t *testing.T, calls *dryRunPluginCalls, capabilities ...resourcev2.Capability,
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
				return storedRecord(request.DryRun), nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close() })
	return controller
}

func updateCapability(dryRun bool) resourcev2.Capability {
	return resourcev2.Capability{
		Operation: resourcev2.OperationMutationUpdate, Scope: resourcev2.QueryScope{}, DryRun: dryRun,
	}
}

func TestAMutationDryRunReachesTheProviderAndItsAnswerComesBack(t *testing.T) {
	calls := &dryRunPluginCalls{}
	client := NewClient(pipe(t, serverOf(dryRunPlugin(t, calls, updateCapability(true)))))
	ctx := acceptedCatalogContext(context.Background(), t, client, testGet().Route)

	got, err := client.MutateDryRun(ctx, dryRunRequest(true))
	if err != nil {
		t.Fatal(err)
	}
	if calls.writes.Load() != 0 || calls.dryRuns.Load() != 1 {
		t.Fatalf("provider saw %d writes and %d dry runs; want one dry run and no write",
			calls.writes.Load(), calls.dryRuns.Load())
	}
	if !got.Body.Map["dry"].Bool {
		t.Fatalf("the provider's answer was not returned: %+v", got.Body)
	}

	got, err = client.Mutate(ctx, dryRunRequest(false))
	if err != nil {
		t.Fatal(err)
	}
	if calls.writes.Load() != 1 || calls.dryRuns.Load() != 1 || got.Body.Map["dry"].Bool {
		t.Fatal("a request without DryRun did not go to Mutate alone")
	}
	// Mutate takes no dry run, and the dry run lane takes no write.
	if _, err = client.Mutate(ctx, dryRunRequest(true)); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("Mutate took a dry run: %v", err)
	}
	if _, err = client.MutateDryRun(ctx, dryRunRequest(false)); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("MutateDryRun took a write: %v", err)
	}
	if calls.writes.Load() != 1 || calls.dryRuns.Load() != 1 {
		t.Fatal("a request on the wrong lane reached the provider")
	}
}

// oldSDKPlugin is the worst case of a plugin that predates the dry run: it reads the wire loosely, ignores a field
// it does not know and performs the update it is sent, whatever the field says. It is not SDK v0.58.0, whose strict
// codec refuses an unknown field (see beforeDryRun); it is the counter that proves no dry run is ever sent to any
// plugin that does not state the trait. traits is what it states, flagged whether its catalog declares a dry run.
type oldSDKPlugin struct {
	resourcepb.UnimplementedResourceProviderServer

	traits  []string
	flagged bool // The catalog carries Capability.dry_run, which only a plugin that lies about its SDK would send.
	writes  atomic.Int32
	mutates atomic.Int32
}

func (s *oldSDKPlugin) Call(_ context.Context, in *resourcepb.Request) (*resourcepb.Response, error) {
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
			capability.DryRun = s.flagged
		}
		return &resourcepb.Response{Version: contract.ResourceWire, Result: &resourcepb.Response_Catalog{Catalog: p}}, nil
	case in.GetMutate() != nil:
		s.mutates.Add(1)
		s.writes.Add(1) // An old SDK has no dry run: every Mutate it is sent is a write.
		p, err := resourcev2.ToProtoRecord(storedRecord(false))
		if err != nil {
			return nil, err
		}
		return &resourcepb.Response{Version: contract.ResourceWire, Result: &resourcepb.Response_Record{Record: p}}, nil
	default:
		return nil, unsupported("not served by the fixture")
	}
}

func oldPluginClient(t *testing.T, plugin *oldSDKPlugin) *Client {
	t.Helper()
	s := grpc.NewServer()
	resourcepb.RegisterResourceProviderServer(s, plugin)
	return NewClient(pipe(t, s))
}

// The rule of the feature: a dry run is sent only to a plugin that declared it. A plugin on an older SDK ignores
// dry_run and would perform the write, so no way of asking may put one on the wire for it.
func TestAPluginThatDeclaredNoDryRunIsNeverSentOne(t *testing.T) {
	for _, tc := range []struct {
		name   string
		plugin *oldSDKPlugin
	}{
		{"an old plugin: no trait, no flag", &oldSDKPlugin{traits: []string{}}},
		{
			"a plugin that states the trait and declares no flag",
			&oldSDKPlugin{traits: []string{string(resourcev2.FeatureMutationDryRun)}},
		},
		{"a plugin that sends the flag and states no trait", &oldSDKPlugin{traits: []string{}, flagged: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := oldPluginClient(t, tc.plugin)
			ctx := resourcev2.WithCatalogRevision(context.Background(), "dry-1")
			_, err := client.MutateDryRun(ctx, dryRunRequest(true))
			if resourcev2.ErrorCode(err) == "" {
				t.Fatalf("a dry run to a plugin that declared none was answered: %v", err)
			}
			if tc.plugin.mutates.Load() != 0 || tc.plugin.writes.Load() != 0 {
				t.Fatalf("%d Mutate requests, %d writes, reached a plugin that declared no dry run",
					tc.plugin.mutates.Load(), tc.plugin.writes.Load())
			}
		})
	}

	// The same plugin takes an ordinary update, so the fixture does write when it is asked to.
	plugin := &oldSDKPlugin{traits: []string{}}
	client := oldPluginClient(t, plugin)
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
func TestADryRunForAPluginWithoutTheTraitIsRefusedBeforeAdmission(t *testing.T) {
	plugin := &oldSDKPlugin{traits: []string{}}
	client := oldPluginClient(t, plugin)
	_, err := client.MutateDryRun(context.Background(), dryRunRequest(true)) // No catalog revision either.
	if resourcev2.ErrorCode(err) != "UNSUPPORTED" || !strings.Contains(err.Error(), "mutation dry run unsupported") {
		t.Fatalf("got %v, want the trait's UNSUPPORTED", err)
	}
	if plugin.mutates.Load() != 0 {
		t.Fatal("a Mutate request was sent")
	}
	if _, err = client.MutateDryRun(context.Background(), resourcev2.MutationRequest{
		Route: testGet().Route, Reference: testGet().Reference, Operation: "delete", DryRun: true,
		Input: resourcev2.Value{Kind: "null"},
	}); resourcev2.ErrorCode(err) != "INVALID_REQUEST" || plugin.mutates.Load() != 0 {
		t.Fatalf("a dry run of delete: %v, %d requests sent", err, plugin.mutates.Load())
	}
}

// A plugin states the trait, and sends the capability flag, only to a host that announced the trait: a host that
// predates it would refuse the plugin's trait list and its catalog.
func TestMutationDryRunIsStatedAndDeclaredOnlyToAHostThatAnnouncesIt(t *testing.T) {
	hosts := []announcingHost{
		{"a host that announces nothing", nil, false},
		{"a host that announces an empty list", []string{""}, false},
		{"a host of SDK v0.58", []string{v058Announces}, false},
		{"a host that announces it", []string{"mutationDryRun"}, true},
		{"a host that announces it among others", []string{"pointReads, mutationDryRun"}, true},
		{"a host that announces it on a second header", []string{"pointReads", "mutationDryRun"}, true},
		{"this SDK's client", []string{thisSDKAnnounces}, true},
	}
	calls := &dryRunPluginCalls{}
	conn := pipe(t, serverOf(dryRunPlugin(t, calls, updateCapability(true))))
	for _, host := range hosts {
		told := rawFeatures(t, conn, host.announced...)
		if got := slices.Contains(told, resourcev2.FeatureMutationDryRun); got != host.asked {
			t.Errorf("%s was told %v: stated = %v", host.name, told, got)
		}
		if err := resourcev2.ValidateFeatures(resourcev2.FeatureSet{Traits: told}); err != nil {
			t.Errorf("%s was told a list ValidateFeatures refuses: %v", host.name, err)
		}
		if got := rawCatalogFlag(t, conn, host.announced...); got != host.asked {
			t.Errorf("%s was sent dry_run = %v in the catalog", host.name, got)
		}
	}
	client := NewClient(conn)
	features, err := client.Features(t.Context())
	if err != nil || !features.Has(resourcev2.FeatureMutationDryRun) {
		t.Fatalf("this SDK's client was told %v, %v", features.Traits, err)
	}
	catalog, err := client.Catalog(t.Context(), resourcev2.CatalogRequest{Route: testGet().Route})
	if err != nil || !catalog.Types[0].Capabilities[0].DryRun {
		t.Fatalf("this SDK's client lost the flag: %+v, %v", catalog, err)
	}
}

// rawCatalogFlag reports whether the first capability of the catalog carries dry_run for a host that announced
// the traits given.
func rawCatalogFlag(t *testing.T, conn grpc.ClientConnInterface, announced ...string) bool {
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
	return out.GetCatalog().GetTypes()[0].GetCapabilities()[0].GetDryRun()
}

func TestTheClientAnnouncesMutationDryRun(t *testing.T) {
	md, _ := metadata.FromOutgoingContext(announceFeatureExtensions(context.Background()))
	values := md.Get(featureExtensionsMetadata)
	if len(values) != 1 || !slices.Contains(strings.Split(values[0], ","), string(resourcev2.FeatureMutationDryRun)) {
		t.Fatalf("the client announced %v", values)
	}
	if len(values[0]) > maxFeatureExtensionsBytes {
		t.Fatalf("the announcement is %d bytes, over the %d a plugin reads", len(values[0]), maxFeatureExtensionsBytes)
	}
	if values[0] != thisSDKAnnounces {
		t.Fatalf("the client announced %q, the fixture says %q", values[0], thisSDKAnnounces)
	}
	if slices.Contains(baselineFeatures, resourcev2.FeatureMutationDryRun) {
		t.Fatal("the frozen baseline holds mutationDryRun: a host that predates it would refuse its plugin")
	}
}

// rawMutate sends a Mutate request as a caller that skips the client: the announcement is what the test says.
func rawMutate(
	ctx context.Context, t *testing.T, conn grpc.ClientConnInterface, request resourcev2.MutationRequest, announced string,
) error {
	t.Helper()
	input, err := resourcev2.ToProtoMutationRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	if announced != "" {
		ctx = metadata.AppendToOutgoingContext(ctx, featureExtensionsMetadata, announced)
	}
	var out resourcepb.Response
	return domainError(conn.Invoke(ctx, resourcepb.ResourceProvider_Call_FullMethodName, &resourcepb.Request{
		Version: contract.ResourceWire, Operation: &resourcepb.Request_Mutate{Mutate: input},
	}, &out))
}

// A plugin on this SDK refuses a dry run itself, before its provider: from a host that did not announce the
// trait, and for a capability that does not declare it.
func TestThePluginServerRefusesAnUndeclaredDryRunBeforeItsProvider(t *testing.T) {
	for _, tc := range []struct {
		name       string
		capability resourcev2.Capability
		announced  string
		want       string
	}{
		{"a host that did not announce the trait", updateCapability(true), "", "UNSUPPORTED"},
		{"a host of SDK v0.58", updateCapability(true), v058Announces, "UNSUPPORTED"},
		{"a capability that does not declare it", updateCapability(false), thisSDKAnnounces, "UNSUPPORTED"},
		{"a declared capability and a host that announced", updateCapability(true), thisSDKAnnounces, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := &dryRunPluginCalls{}
			conn := pipe(t, serverOf(dryRunPlugin(t, calls, tc.capability)))
			ctx := acceptedWireContext(context.Background(), t, NewClient(conn), testGet().Route)
			err := rawMutate(ctx, t, conn, dryRunRequest(true), tc.announced)
			if got := resourcev2.ErrorCode(err); got != tc.want {
				t.Fatalf("got %q (%v), want %q", got, err, tc.want)
			}
			wantDryRuns := int32(0)
			if tc.want == "" {
				wantDryRuns = 1
			}
			if calls.dryRuns.Load() != wantDryRuns || calls.writes.Load() != 0 {
				t.Fatalf("the provider saw %d dry runs and %d writes, want %d and 0",
					calls.dryRuns.Load(), calls.writes.Load(), wantDryRuns)
			}
		})
	}
}

// A host that predates the dry run gets the catalog it can admit, and no way to ask for one.
func TestAHostThatPredatesMutationDryRunIsSentNeitherTheFlagNorTheTrait(t *testing.T) {
	calls := &dryRunPluginCalls{}
	server := grpc.NewServer(withoutAnnounced(resourcev2.FeatureMutationDryRun)...)
	RegisterServer(server, dryRunPlugin(t, calls, updateCapability(true)))
	client := NewClient(pipe(t, server))
	catalog, err := client.Catalog(t.Context(), resourcev2.CatalogRequest{Route: testGet().Route})
	if err != nil {
		t.Fatal(err)
	}
	if catalog.Types[0].Capabilities[0].DryRun {
		t.Fatal("a host that predates the dry run was sent a field it refuses")
	}
	features, err := client.Features(t.Context())
	if err != nil || features.Has(resourcev2.FeatureMutationDryRun) {
		t.Fatalf("a host that predates the dry run was told %v, %v", features.Traits, err)
	}
	ctx := acceptedCatalogContext(context.Background(), t, client, testGet().Route)
	_, err = client.MutateDryRun(ctx, dryRunRequest(true))
	if resourcev2.ErrorCode(err) != "UNSUPPORTED" || calls.dryRuns.Load() != 0 || calls.writes.Load() != 0 {
		t.Fatalf("dry run: %v, %d dry runs, %d writes", err, calls.dryRuns.Load(), calls.writes.Load())
	}
	if _, err = client.Mutate(ctx, dryRunRequest(false)); err != nil || calls.writes.Load() != 1 {
		t.Fatalf("a plain update: %v, %d writes", err, calls.writes.Load())
	}
}

// mutatorOnlyPlugin is a direct provider on this SDK that implements Mutate and no dry run handler, and lists the
// trait and declares the flag anyway: a catalog that wrongly claims support.
type mutatorOnlyPlugin struct {
	writes  atomic.Int32
	flagged bool
}

func (p *mutatorOnlyPlugin) Catalog(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	return dryRunCatalog(updateCapability(p.flagged)), nil
}

func (p *mutatorOnlyPlugin) Features(context.Context) (resourcev2.FeatureSet, error) {
	return resourcev2.FeatureSet{Traits: []resourcev2.Feature{resourcev2.FeatureMutationDryRun}}, nil
}

func (p *mutatorOnlyPlugin) Mutate(context.Context, resourcev2.MutationRequest) (resourcev2.Record, error) {
	p.writes.Add(1)
	return storedRecord(false), nil
}

// The server never calls Mutate for a dry run. A provider that implements only Mutate and claims a dry run in its
// catalog has its catalog refused, and a dry run sent to it anyway is refused before its handler.
func TestTheServerNeverCallsMutateForADryRun(t *testing.T) {
	for _, flagged := range []bool{true, false} {
		plugin := &mutatorOnlyPlugin{flagged: flagged}
		conn := pipe(t, serverOf(plugin))
		client := NewClient(conn)
		_, err := client.Catalog(t.Context(), resourcev2.CatalogRequest{Route: testGet().Route})
		if flagged != (resourcev2.ErrorCode(err) == "INVALID_REQUEST") {
			t.Fatalf("flagged = %v: the catalog was answered %v", flagged, err)
		}
		ctx, err := outgoingSession(resourcev2.WithCatalogRevision(context.Background(), "dry-1"))
		if err != nil {
			t.Fatal(err)
		}
		if err = rawMutate(ctx, t, conn, dryRunRequest(true), thisSDKAnnounces); resourcev2.ErrorCode(err) == "" {
			t.Fatalf("flagged = %v: a dry run was answered by a provider with no dry run handler", flagged)
		}
		if plugin.writes.Load() != 0 {
			t.Fatalf("flagged = %v: Mutate was called %d times for a dry run", flagged, plugin.writes.Load())
		}
	}
}
