package plugin

import (
	"context"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// legacyFeatureNames are the traits resourcev2.ValidateFeatures accepts in SDK
// v0.26.0, the last release before extension traits, in the order its switch lists
// them. It is a frozen copy of what every host built on that release or an earlier
// one can read: nothing is ever added to it.
var legacyFeatureNames = []resourcev2.Feature{
	"connections", "connectionReadiness", "connectionBrowser", "connectionOverlay", "scopeValues",
	"presentation", "schemaResolver", "schemaDocuments", "relationships", "health", "actionCatalog",
	"streamingActions", "sourceSessions", "bestEffortUpdates", "connectionMetadata",
}

// legacyValidateFeatures is resourcev2.ValidateFeatures as SDK v0.26.0 ships it, and
// so the reader of every host built on that release or an earlier one: it refuses a
// trait it does not know, and a host that cannot validate what a plugin advertises
// does not start the plugin.
func legacyValidateFeatures(f resourcev2.FeatureSet) error {
	seen := make(map[resourcev2.Feature]bool, len(f.Traits))
	for _, trait := range f.Traits {
		if seen[trait] {
			return resourcev2.NewError("INVALID_REQUEST", "duplicate ancillary feature")
		}
		seen[trait] = true
		if !slices.Contains(legacyFeatureNames, trait) {
			return resourcev2.NewError("UNSUPPORTED", "unknown ancillary feature")
		}
	}
	if seen["sourceSessions"] && seen["bestEffortUpdates"] {
		return resourcev2.NewError("INVALID_REQUEST", "legacy updates conflict with source sessions")
	}
	return nil
}

// everyOptionalInterface implements every optional interface DetectFeatures looks
// for, through embedded nil interfaces: Features only asks what a provider
// implements and never calls it. An optional interface added later belongs here, and
// in the count of the test below.
type everyOptionalInterface struct {
	qualifiedProvider
	resourcev2.ConnectionLifecycle
	resourcev2.ConnectionReadinessProvider
	resourcev2.ConnectionBrowser
	resourcev2.ConnectionOverlayProvider
	resourcev2.ScopeValuesWatcher
	resourcev2.PresentationProvider
	resourcev2.SchemaResolver
	resourcev2.SchemaDocumentProvider
	resourcev2.RelationshipProvider
	resourcev2.HealthProvider
	resourcev2.ActionCatalog
	resourcev2.StreamingActioner
	resourcev2.SourceProvider
	resourcev2.ConnectionMetadataProvider
}

// Whatever a plugin implements, a host that announced nothing is told a list its own
// validator accepts and that holds every trait it could read, and a host that
// announced what this SDK's client announces loses nothing.
func TestAnOldHostIsToldOnlyWhatItCanReadWhateverThePluginImplements(t *testing.T) {
	provider := &everyOptionalInterface{}
	detected, err := resourcev2.DetectFeatures(context.Background(), provider)
	if err != nil {
		t.Fatal(err)
	}
	const optionalInterfaces = 15
	if len(detected.Traits) != optionalInterfaces {
		t.Fatalf("the provider implements %d of the %d optional interfaces: %v", len(detected.Traits), optionalInterfaces, detected.Traits)
	}
	s := grpc.NewServer()
	RegisterServer(s, provider)
	conn := pipe(t, s)

	told := rawFeatures(t, conn)
	if err := legacyValidateFeatures(resourcev2.FeatureSet{Traits: told}); err != nil {
		t.Fatalf("a host built on SDK v0.26.0 would not start this plugin: %v (told %v)", err, told)
	}
	for _, trait := range detected.Traits {
		if readable := slices.Contains(legacyFeatureNames, trait); slices.Contains(told, trait) != readable {
			t.Errorf("trait %s: told to a host that announced nothing = %v, but such a host can read it = %v",
				trait, slices.Contains(told, trait), readable)
		}
	}
	for _, trait := range []resourcev2.Feature{
		resourcev2.FeatureActionCancellation, resourcev2.FeaturePreparedActions, resourcev2.FeatureActionReceipts,
	} {
		if slices.Contains(told, trait) {
			t.Errorf("a host that announced nothing was told %s, which it does not know", trait)
		}
	}

	got, err := NewClient(conn).Features(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	// The SDK's server states the traits it serves besides what the plugin implements.
	want := slices.Sorted(slices.Values(append([]resourcev2.Feature{
		resourcev2.FeatureActionCancellation, resourcev2.FeaturePreparedActions, resourcev2.FeatureActionReceipts,
	}, detected.Traits...)))
	if !slices.Equal(slices.Sorted(slices.Values(got.Traits)), want) {
		t.Fatalf("the SDK's own client was told %v, want everything the plugin implements and states: %v", got.Traits, want)
	}
}

// A trait outside the baseline is stated only to a host that announced it, whatever
// its name: a trait added after SDK v0.26.0 is withheld from every host that has not
// asked for it, with no list to extend first.
func TestFeatureStatementWithholdsEveryTraitOutsideTheBaseline(t *testing.T) {
	// The last two are not traits this SDK has heard of.
	stated := resourcev2.FeatureSet{Traits: []resourcev2.Feature{
		"connections", "scopeValues", "scopeValuesWatch", "futureTrait", "anotherFutureTrait",
	}}
	original := slices.Clone(stated.Traits)
	announced := func(values ...string) context.Context {
		return metadata.NewIncomingContext(
			context.Background(), metadata.MD{"omniview-resource-feature-extensions": values},
		)
	}
	for _, tc := range []struct {
		name string
		ctx  context.Context
		want []resourcev2.Feature
	}{
		{"no announcement", context.Background(), []resourcev2.Feature{"connections", "scopeValues"}},
		{"an empty announcement", announced(""), []resourcev2.Feature{"connections", "scopeValues"}},
		{"one trait", announced("futureTrait"), []resourcev2.Feature{"connections", "scopeValues", "futureTrait"}},
		{
			"two on one header", announced("scopeValuesWatch, anotherFutureTrait"),
			[]resourcev2.Feature{"connections", "scopeValues", "scopeValuesWatch", "anotherFutureTrait"},
		},
		{
			"two on two headers", announced("futureTrait", "scopeValuesWatch"),
			[]resourcev2.Feature{"connections", "scopeValues", "scopeValuesWatch", "futureTrait"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := withAnnouncedExtensions(tc.ctx, stated); !slices.Equal(got.Traits, tc.want) {
				t.Fatalf("stated %v, want %v", got.Traits, tc.want)
			}
		})
	}
	if !slices.Equal(stated.Traits, original) {
		t.Fatalf("the provider's own trait list was rewritten: %v", stated.Traits)
	}
}

// What the client announces is every extension trait this SDK understands, and only
// those: a trait old hosts already know is not an extension, and one this SDK
// refuses itself is not understood. The plugin reads at most 1024 bytes of a
// value, so an announcement past it would be ignored whole.
func TestTheClientAnnouncesOnlyExtensionsThisSDKUnderstandsWithinTheCap(t *testing.T) {
	md, _ := metadata.FromOutgoingContext(announceFeatureExtensions(context.Background()))
	values := md.Get("omniview-resource-feature-extensions")
	if len(values) != 1 {
		t.Fatalf("the client announced on %d headers, want one", len(values))
	}
	if len(values[0]) > 1024 {
		t.Fatalf("the announcement is %d bytes, and a plugin ignores one over 1024", len(values[0]))
	}
	for name := range strings.SplitSeq(values[0], ",") {
		trait := resourcev2.FeatureSet{Traits: []resourcev2.Feature{resourcev2.Feature(name)}}
		if err := resourcev2.ValidateFeatures(trait); err != nil {
			t.Errorf("the client announces %q, which this SDK refuses: %v", name, err)
		}
		if err := legacyValidateFeatures(trait); err == nil {
			t.Errorf("the client announces %q, which every host already reads: it is not an extension", name)
		}
	}
}

// The baseline is the v0.26.0 trait set and nothing else: a trait added to it would
// be stated to hosts that refuse it, and one dropped from it withheld from hosts
// that read it.
func TestTheBaselineIsTheTraitSetOfSDKv0_26_0(t *testing.T) {
	if got, want := slices.Sorted(slices.Values(baselineFeatures)), slices.Sorted(slices.Values(legacyFeatureNames)); !slices.Equal(got, want) {
		t.Fatalf("the baseline is %v, want the traits SDK v0.26.0 accepts: %v", got, want)
	}
}
