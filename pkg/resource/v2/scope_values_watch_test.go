package resourcev2

import (
	"context"
	"slices"
	"testing"
)

type catalogOnlyStub struct{}

func (catalogOnlyStub) Catalog(context.Context, CatalogRequest) (Catalog, error) {
	return Catalog{}, nil
}

type scopeValuesStub struct{ catalogOnlyStub }

func (scopeValuesStub) ScopeValues(context.Context, AccessRoute, string) ([]string, error) {
	return nil, nil
}

type scopeWatcherStub struct{ scopeValuesStub }

func (scopeWatcherStub) WatchScopeValues(context.Context, AccessRoute, string, func()) error {
	return nil
}

// scopeWatchWithoutValuesStub has the watch method and not the values it invalidates.
type scopeWatchWithoutValuesStub struct{ catalogOnlyStub }

func (scopeWatchWithoutValuesStub) WatchScopeValues(context.Context, AccessRoute, string, func()) error {
	return nil
}

type declaredCatalogStub struct {
	catalogOnlyStub

	traits []Feature
}

func (s declaredCatalogStub) Features(context.Context) (FeatureSet, error) {
	return FeatureSet{Traits: s.traits}, nil
}

type declaredWatcherStub struct {
	scopeWatcherStub

	traits []Feature
}

func (s declaredWatcherStub) Features(context.Context) (FeatureSet, error) {
	return FeatureSet{Traits: s.traits}, nil
}

func TestDetectFeaturesAdvertisesScopeValuesWatchOnlyForAWatcher(t *testing.T) {
	both := []Feature{FeatureScopeValues, FeatureScopeValuesWatch}
	for _, tc := range []struct {
		name     string
		provider Provider
		values   bool
		watch    bool
	}{
		{"catalog only", catalogOnlyStub{}, false, false},
		{"values", scopeValuesStub{}, true, false},
		{"watch without the values it invalidates", scopeWatchWithoutValuesStub{}, false, false},
		{"values and watch", scopeWatcherStub{}, true, true},
		{"watch declared without an implementation", declaredCatalogStub{traits: both}, true, false},
		{"watch declared and implemented", declaredWatcherStub{traits: both}, true, true},
		{"watch implemented and not declared", declaredWatcherStub{traits: []Feature{FeatureScopeValues}}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			features, err := DetectFeatures(context.Background(), tc.provider)
			if err != nil {
				t.Fatal(err)
			}
			if features.Has(FeatureScopeValues) != tc.values || features.Has(FeatureScopeValuesWatch) != tc.watch {
				t.Fatalf("advertised %v, want values %v watch %v", features.Traits, tc.values, tc.watch)
			}
		})
	}
}

func TestDetectFeaturesLeavesADeclaredTraitListAlone(t *testing.T) {
	declared := []Feature{FeatureScopeValues, FeatureScopeValuesWatch, FeatureHealth}
	want := slices.Clone(declared)
	features, err := DetectFeatures(context.Background(), declaredCatalogStub{traits: declared})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(features.Traits, []Feature{FeatureScopeValues, FeatureHealth}) {
		t.Fatalf("uninstalled watch not withdrawn: %v", features.Traits)
	}
	if !slices.Equal(declared, want) {
		t.Fatalf("the provider's own trait list was rewritten: %v", declared)
	}
}

func TestValidateFeaturesAdmitsScopeValuesWatchOnce(t *testing.T) {
	if err := ValidateFeatures(FeatureSet{Traits: []Feature{FeatureScopeValues, FeatureScopeValuesWatch}}); err != nil {
		t.Fatalf("the trait is not admitted: %v", err)
	}
	err := ValidateFeatures(FeatureSet{Traits: []Feature{FeatureScopeValuesWatch, FeatureScopeValuesWatch}})
	if ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("duplicate trait: %v", err)
	}
}
