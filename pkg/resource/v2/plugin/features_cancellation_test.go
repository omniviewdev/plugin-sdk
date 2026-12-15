package plugin

import (
	"context"
	"slices"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// actionCancellation is an extension trait, never part of the frozen baseline: a plugin
// states it only to a host that announced it. A host built on an SDK that predates it
// refuses a trait it does not know, and does not start the plugin, so it must be told
// a list its own validator accepts.
func TestActionCancellationIsStatedOnlyToAHostThatAnnouncesIt(t *testing.T) {
	// The traits a host of SDK v0.34 can read: the baseline and the four extensions
	// that came after it.
	knownToV034 := append(slices.Clone(legacyFeatureNames),
		"scopeValuesWatch", "derivedFacts", "environmentIdentity", "historyDeclarations")
	for _, tc := range []struct {
		name     string
		provider resourcev2.Provider
	}{
		{"a plugin with actions", &scriptedActions{descriptors: []sdkaction.Descriptor{scriptedStreaming()}}},
		{"a plugin without any", &countProvider{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := grpc.NewServer()
			RegisterServer(s, tc.provider)
			conn := pipe(t, s)
			for _, host := range []struct {
				name      string
				announced []string
				stated    bool
			}{
				{"a host that announces nothing", nil, false},
				{"a host that announces an empty list", []string{""}, false},
				{"a host of SDK v0.34", []string{"scopeValuesWatch,derivedFacts,environmentIdentity,historyDeclarations"}, false},
				{"a host that announces it", []string{"actionCancellation"}, true},
				{"a host that announces it among others", []string{"scopeValuesWatch, actionCancellation"}, true},
				{"a host that announces it on a second header", []string{"scopeValuesWatch", "actionCancellation"}, true},
				{"this SDK's client", []string{thisSDKAnnounces}, true},
			} {
				told := rawFeatures(t, conn, host.announced...)
				if got := slices.Contains(told, resourcev2.FeatureActionCancellation); got != host.stated {
					t.Errorf("%s was told %v: stated = %v, want %v", host.name, told, got, host.stated)
				}
				if err := resourcev2.ValidateFeatures(resourcev2.FeatureSet{Traits: told}); err != nil {
					t.Errorf("%s was told a list ValidateFeatures refuses: %v (told %v)", host.name, err, told)
				}
				if host.stated {
					continue
				}
				// A host that did not announce it reads what it was told with its own validator.
				for _, trait := range told {
					known := slices.Contains(legacyFeatureNames, trait)
					if len(host.announced) != 0 && host.announced[0] != "" {
						known = slices.Contains(knownToV034, trait)
					}
					if !known {
						t.Errorf("%s was told %q, which it cannot read (told %v)", host.name, trait, told)
					}
				}
			}

			got, err := NewClient(conn).Features(context.Background())
			if err != nil || !got.Has(resourcev2.FeatureActionCancellation) {
				t.Fatalf("this SDK's client was told %v, %v: want actionCancellation", got.Traits, err)
			}
		})
	}
}

// The client announces the trait on every call, so the plugin it talks to states it.
func TestTheClientAnnouncesActionCancellation(t *testing.T) {
	md, _ := metadata.FromOutgoingContext(announceFeatureExtensions(context.Background()))
	values := md.Get(featureExtensionsMetadata)
	if len(values) != 1 || !slices.Contains(strings.Split(values[0], ","), string(resourcev2.FeatureActionCancellation)) {
		t.Fatalf("the client announced %v", values)
	}
	if slices.Contains(baselineFeatures, resourcev2.FeatureActionCancellation) {
		t.Fatal("the frozen baseline holds actionCancellation: a host that predates it would refuse its plugin")
	}
}

func TestActionReceiptsRequireAnIndependentAnnouncement(t *testing.T) {
	s := grpc.NewServer()
	RegisterServer(s, &countProvider{})
	conn := pipe(t, s)

	for _, host := range []struct {
		name      string
		announced []string
		want      bool
	}{
		{name: "legacy"},
		{name: "cancellation and prepared actions only", announced: []string{"actionCancellation,preparedActions"}},
		{name: "unknown extension", announced: []string{"actionReceiptsV2"}},
		{name: "receipts only", announced: []string{"actionReceipts"}, want: true},
	} {
		t.Run(host.name, func(t *testing.T) {
			got := rawFeatures(t, conn, host.announced...)
			if slices.Contains(got, resourcev2.FeatureActionReceipts) != host.want {
				t.Fatalf("stated %v, want actionReceipts = %v", got, host.want)
			}
		})
	}
}

// The server states its action traits once, even when the provider also lists them.
func TestSDKActionTraitsAreStatedOnce(t *testing.T) {
	ctx := metadata.NewIncomingContext(t.Context(), metadata.Pairs(featureExtensionsMetadata, thisSDKAnnounces))
	declared := []resourcev2.Feature{
		resourcev2.FeatureActionCatalog, resourcev2.FeatureActionCancellation, resourcev2.FeatureActionReceipts,
	}
	own := resourcev2.FeatureSet{Traits: slices.Clone(declared)}
	stated := serverFeatures(ctx, own, false)
	if want := append(slices.Clone(declared), resourcev2.FeaturePreparedActions); !slices.Equal(stated.Traits, want) {
		t.Fatalf("stated %v, want %v", stated.Traits, want)
	}
	if !slices.Equal(own.Traits, declared) {
		t.Fatalf("the provider's own list was rewritten: %v", own.Traits)
	}
	if legacy := serverFeatures(t.Context(), own, false); !slices.Equal(legacy.Traits, declared[:1]) {
		t.Fatalf("stated %v to a host that did not announce extensions, want %v", legacy.Traits, declared[:1])
	}
	if again := serverFeatures(ctx, stated, false); !slices.Equal(again.Traits, stated.Traits) {
		t.Fatalf("stated %v, want %v", again.Traits, stated.Traits)
	}
	// A provider that answers a dry run adds the trait once, and never to the provider's own list.
	previewing := serverFeatures(ctx, own, true)
	wantPreviewing := append(slices.Clone(stated.Traits), resourcev2.FeatureActionPreview)
	if !slices.Equal(previewing.Traits, wantPreviewing) {
		t.Fatalf("stated %v, want %v", previewing.Traits, wantPreviewing)
	}
	if again := serverFeatures(ctx, previewing, true); !slices.Equal(again.Traits, previewing.Traits) {
		t.Fatalf("stated %v, want %v", again.Traits, previewing.Traits)
	}
	if !slices.Equal(own.Traits, declared) {
		t.Fatalf("the provider's own list was rewritten: %v", own.Traits)
	}
}
