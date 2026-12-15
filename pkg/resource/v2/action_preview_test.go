package resourcev2_test

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

var _ resourcev2.ActionPreviewer = (*resourcev2.Controller[struct{}])(nil)

// previewCalls counts what reached a provider's handlers: the write handler panics, so a dry run that reaches it fails
// loudly, and the count shows it when a recover hides the panic.
type previewCalls struct{ writes, previews atomic.Int32 }

func previewConfig() resourcev2.Config[string] {
	return resourcev2.Config[string]{Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
		return resourcev2.Catalog{
			Provider: "test", Revision: "catalog-1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
			Types: []resourcev2.ResourceType{{
				Type:               "opaque/type",
				IdentityDimensions: []resourcev2.Dimension{},
				QueryDimensions:    []resourcev2.Dimension{},
				Representations:    []resourcev2.Representation{{ID: "document", Revision: "representation-1"}},
				Capabilities:       []resourcev2.Capability{{Operation: resourcev2.OperationAction, Scope: resourcev2.QueryScope{}}},
			}},
		}, nil
	}}
}

func previewDeclared() []sdkaction.Descriptor {
	return []sdkaction.Descriptor{
		{ID: "scale", Scope: sdkaction.ScopeType, Effect: sdkaction.EffectWrite, Preview: sdkaction.PreviewDryRun},
		{ID: "plain", Scope: sdkaction.ScopeType, Effect: sdkaction.EffectWrite},
	}
}

type previewHandler = func(context.Context, resourcev2.ActionRequest) (sdkaction.Preview, error)

func previewRegistration(
	calls *previewCalls, preview previewHandler, actions []sdkaction.Descriptor,
) resourcev2.Registration[string] {
	return resourcev2.Registration[string]{
		Type: "opaque/type", Actions: actions,
		Action: func(context.Context, *string, resourcev2.ActionRequest) (resourcev2.Value, error) {
			calls.writes.Add(1)
			panic("a dry run reached the write handler")
		},
		PreviewAction: func(ctx context.Context, _ *string, request resourcev2.ActionRequest) (sdkaction.Preview, error) {
			calls.previews.Add(1)
			return preview(ctx, request)
		},
	}
}

func newPreviewController(t *testing.T, cfg resourcev2.Config[string]) *resourcev2.Controller[string] {
	t.Helper()
	controller, err := resourcev2.NewController(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := controller.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	return controller
}

func previewController(
	t *testing.T, calls *previewCalls, preview previewHandler, actions []sdkaction.Descriptor,
) (*resourcev2.Controller[string], context.Context) {
	t.Helper()
	cfg := previewConfig()
	cfg.Registrations = []resourcev2.Registration[string]{previewRegistration(calls, preview, actions)}
	controller := newPreviewController(t, cfg)
	catalog, err := controller.Catalog(t.Context(), resourcev2.CatalogRequest{Route: previewRoute()})
	if err != nil {
		t.Fatal(err)
	}
	return controller, resourcev2.WithCatalogRevision(t.Context(), catalog.Revision)
}

func previewRoute() resourcev2.AccessRoute { return resourcev2.AccessRoute{Connection: "explicit"} }

func previewRequest(action string) resourcev2.ActionRequest {
	return resourcev2.ActionRequest{
		Route: previewRoute(),
		TypeTarget: &resourcev2.TypeActionTarget{
			Provider: "test", Authority: "authority", Type: "opaque/type", Scope: resourcev2.QueryScope{},
		},
		Action: action,
		Input:  resourcev2.Value{Kind: "null"},
	}
}

func previewAnswer() sdkaction.Preview {
	return sdkaction.Preview{
		Changes:  []sdkaction.Change{{Path: "/spec/replicas", Op: sdkaction.ChangeReplace, Before: "3", After: "5"}},
		Warnings: []string{},
		Blockers: []string{"The quota is used up."},
	}
}

func answers(p sdkaction.Preview) previewHandler {
	return func(context.Context, resourcev2.ActionRequest) (sdkaction.Preview, error) { return p, nil }
}

func TestControllerPreviewActionIsAnsweredByPreviewActionAlone(t *testing.T) {
	var calls previewCalls
	controller, ctx := previewController(t, &calls, answers(previewAnswer()), previewDeclared())
	for range 3 {
		got, err := controller.PreviewAction(ctx, previewRequest("scale"))
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(got, previewAnswer()) {
			t.Fatalf("preview = %+v", got)
		}
	}
	if calls.previews.Load() != 3 || calls.writes.Load() != 0 {
		t.Fatalf("%d previews and %d writes, want 3 and 0", calls.previews.Load(), calls.writes.Load())
	}
}

func TestControllerPreviewActionRefusesWhatDeclaresNoPreview(t *testing.T) {
	changed := previewDeclared()[0]
	changed.Description = "A description the plugin changed after the host pinned it."
	pinned := previewDeclared()[0].Clone()
	for _, tc := range []struct {
		name    string
		actions []sdkaction.Descriptor
		request func() resourcev2.ActionRequest
		code    string
	}{
		{"an action that declares none", previewDeclared(), func() resourcev2.ActionRequest { return previewRequest("plain") }, "UNSUPPORTED"},
		{"an action that is not advertised", previewDeclared(), func() resourcev2.ActionRequest { return previewRequest("other") }, "UNSUPPORTED"},
		{"an undescribed action", nil, func() resourcev2.ActionRequest { return previewRequest("scale") }, "UNSUPPORTED"},
		{"a pinned descriptor that changed", []sdkaction.Descriptor{changed}, func() resourcev2.ActionRequest {
			r := previewRequest("scale")
			r.ExpectedDescriptor = &pinned
			return r
		}, "RESET_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls previewCalls
			controller, ctx := previewController(t, &calls, answers(previewAnswer()), tc.actions)
			if _, err := controller.PreviewAction(ctx, tc.request()); resourcev2.ErrorCode(err) != tc.code {
				t.Fatalf("got %v, want %s", err, tc.code)
			}
			if calls.previews.Load() != 0 || calls.writes.Load() != 0 {
				t.Fatalf("a refused dry run reached a handler: %d previews, %d writes", calls.previews.Load(), calls.writes.Load())
			}
		})
	}
}

func TestControllerPreviewActionFailuresAreNeverUnknownOutcomes(t *testing.T) {
	tooLong := sdkaction.Preview{Warnings: []string{strings.Repeat("w", sdkaction.MaxPreviewTextBytes+1)}}
	for _, tc := range []struct {
		name string
		do   previewHandler
		code string
	}{
		{"an error of the handler", func(context.Context, resourcev2.ActionRequest) (sdkaction.Preview, error) {
			return previewAnswer(), resourcev2.NewError("UNAVAILABLE", "The backend is unreachable.")
		}, "UNAVAILABLE"},
		{"a preview over its bounds", answers(tooLong), "INTERNAL"},
		{"a panic of the handler", func(context.Context, resourcev2.ActionRequest) (sdkaction.Preview, error) { panic("handler") }, "INTERNAL"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls previewCalls
			controller, ctx := previewController(t, &calls, tc.do, previewDeclared())
			got, err := controller.PreviewAction(ctx, previewRequest("scale"))
			if resourcev2.ErrorCode(err) != tc.code || actionoutcome.IsUnknown(err) {
				t.Fatalf("got %v (unknown outcome %v), want %s", err, actionoutcome.IsUnknown(err), tc.code)
			}
			if !reflect.DeepEqual(got, sdkaction.Preview{}) {
				t.Fatalf("a failed preview returned %+v", got)
			}
		})
	}
}

func TestControllerPreviewActionIsRefusedUnderAStaleCatalog(t *testing.T) {
	var calls previewCalls
	controller, _ := previewController(t, &calls, answers(previewAnswer()), previewDeclared())
	stale := resourcev2.WithCatalogRevision(t.Context(), "catalog-0")
	if _, err := controller.PreviewAction(stale, previewRequest("scale")); resourcev2.ErrorCode(err) != "RESET_REQUIRED" {
		t.Fatalf("a preview under a stale catalog revision = %v, want RESET_REQUIRED", err)
	}
	if calls.previews.Load() != 0 || calls.writes.Load() != 0 {
		t.Fatal("a stale preview reached a handler")
	}
}

// declaredTraits is a provider that reports its own transport traits, as a configurable one does.
type declaredTraits struct{ traits []resourcev2.Feature }

func (declaredTraits) Catalog(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	return resourcev2.Catalog{}, nil
}

func (d declaredTraits) Features(context.Context) (resourcev2.FeatureSet, error) {
	return resourcev2.FeatureSet{Traits: slices.Clone(d.traits)}, nil
}

type previewingTraits struct{ declaredTraits }

func (previewingTraits) PreviewAction(context.Context, resourcev2.ActionRequest) (sdkaction.Preview, error) {
	return sdkaction.Preview{}, nil
}

// A provider that lists actionPreview among its own traits states it only when it implements ActionPreviewer: the trait
// would otherwise promise a dry run that the SDK server could only refuse.
func TestDetectFeaturesWithdrawsActionPreviewWithoutThePreviewer(t *testing.T) {
	listed := []resourcev2.Feature{resourcev2.FeatureActionCatalog, resourcev2.FeatureActionPreview}
	got, err := resourcev2.DetectFeatures(t.Context(), declaredTraits{traits: listed})
	if err != nil || !slices.Equal(got.Traits, []resourcev2.Feature{resourcev2.FeatureActionCatalog}) {
		t.Fatalf("a provider without PreviewAction states %v, %v", got.Traits, err)
	}
	got, err = resourcev2.DetectFeatures(t.Context(), previewingTraits{declaredTraits{traits: listed}})
	if err != nil || !slices.Equal(got.Traits, listed) {
		t.Fatalf("a provider with PreviewAction states %v, %v", got.Traits, err)
	}
	if err = resourcev2.ValidateFeatures(got); err != nil {
		t.Fatal(err)
	}
}

// A registration that declares a preview and cannot answer one fails where it is made, with a message, so that a plugin
// author finds it at once: the descriptor would offer a dry run that only a run could answer.
func TestRegistrationThatDeclaresAPreviewNeedsPreviewAction(t *testing.T) {
	scale := sdkaction.Descriptor{ID: "scale", Scope: sdkaction.ScopeType, Effect: sdkaction.EffectWrite, Preview: sdkaction.PreviewDryRun}
	sync := sdkaction.Descriptor{ID: "sync", Scope: sdkaction.ScopeConnection, Effect: sdkaction.EffectWrite, Preview: sdkaction.PreviewDryRun}
	run := func(context.Context, *string, resourcev2.ActionRequest) (resourcev2.Value, error) {
		return resourcev2.Value{Kind: "null"}, nil
	}
	preview := func(context.Context, *string, resourcev2.ActionRequest) (sdkaction.Preview, error) {
		return sdkaction.Preview{}, nil
	}

	t.Run("type registration", func(t *testing.T) {
		cfg := previewConfig()
		cfg.Registrations = []resourcev2.Registration[string]{{Type: "opaque/type", Actions: []sdkaction.Descriptor{scale}, Action: run}}
		if _, err := resourcev2.NewController(cfg); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
			t.Fatalf("got %v, want INVALID_REQUEST", err)
		}
		cfg.Registrations[0].PreviewAction = preview
		newPreviewController(t, cfg)
	})
	t.Run("connection actions", func(t *testing.T) {
		cfg := previewConfig()
		cfg.ConnectionActions = &resourcev2.ConnectionActionRegistration[string]{Actions: []sdkaction.Descriptor{sync}, Action: run}
		if _, err := resourcev2.NewController(cfg); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
			t.Fatalf("got %v, want INVALID_REQUEST", err)
		}
		cfg.ConnectionActions.PreviewAction = preview
		newPreviewController(t, cfg)
	})
	t.Run("plugin actions", func(t *testing.T) {
		pluginSync := sync
		pluginSync.Scope = sdkaction.ScopePlugin
		cfg := previewConfig()
		cfg.PluginActions = &resourcev2.PluginActionRegistration{
			Actions: []sdkaction.Descriptor{pluginSync},
			Action: func(context.Context, resourcev2.ActionRequest) (resourcev2.Value, error) {
				return resourcev2.Value{Kind: "null"}, nil
			},
		}
		if _, err := resourcev2.NewController(cfg); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
			t.Fatalf("got %v, want INVALID_REQUEST", err)
		}
		var previews atomic.Int32
		cfg.PluginActions.PreviewAction = func(context.Context, resourcev2.ActionRequest) (sdkaction.Preview, error) {
			previews.Add(1)
			return previewAnswer(), nil
		}
		controller := newPreviewController(t, cfg)
		got, err := controller.PreviewAction(t.Context(), resourcev2.ActionRequest{Action: "sync", Input: resourcev2.Value{Kind: "null"}})
		if err != nil || !reflect.DeepEqual(got, previewAnswer()) || previews.Load() != 1 {
			t.Fatalf("plugin action preview = %+v, %v after %d calls", got, err, previews.Load())
		}
	})
	t.Run("dynamic registration", func(t *testing.T) {
		cfg := previewConfig()
		resolved := resourcev2.Registration[string]{Type: "opaque/type", Actions: []sdkaction.Descriptor{scale}, Action: run}
		cfg.ResolveRegistration = func(_ context.Context, _ resourcev2.AccessRoute, typ string) (resourcev2.Registration[string], error) {
			if typ != "opaque/type" {
				return resourcev2.Registration[string]{Type: typ}, nil
			}
			return resolved, nil
		}
		controller := newPreviewController(t, cfg)
		if _, err := controller.GetActions(t.Context(), previewRoute(), "opaque/type"); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
			t.Fatalf("got %v, want INVALID_REQUEST", err)
		}
		resolved.PreviewAction = preview
		if _, err := controller.GetActions(t.Context(), previewRoute(), "opaque/type"); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("a registration that declares none needs none", func(t *testing.T) {
		cfg := previewConfig()
		plain := scale
		plain.Preview = ""
		cfg.Registrations = []resourcev2.Registration[string]{{Type: "opaque/type", Actions: []sdkaction.Descriptor{plain}, Action: run}}
		newPreviewController(t, cfg)
	})
}
