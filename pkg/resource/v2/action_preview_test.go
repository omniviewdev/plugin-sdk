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

// expect fails unless the provider answered exactly this many previews and never wrote.
func (c *previewCalls) expect(t *testing.T, previews int32) {
	t.Helper()
	if gotPreviews, gotWrites := c.previews.Load(), c.writes.Load(); gotPreviews != previews || gotWrites != 0 {
		t.Fatalf("the provider saw %d previews and %d writes, want %d and 0", gotPreviews, gotWrites, previews)
	}
}

// previewCatalog is a catalog of one type, whose actions the provider admits.
func previewCatalog(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	actions := resourcev2.Capability{Operation: resourcev2.OperationAction, Scope: resourcev2.QueryScope{}}
	return resourcev2.Catalog{
		Provider: "test", Revision: "catalog-1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		Types: []resourcev2.ResourceType{{
			Type:               "opaque/type",
			IdentityDimensions: []resourcev2.Dimension{},
			QueryDimensions:    []resourcev2.Dimension{},
			Representations:    []resourcev2.Representation{{ID: "document", Revision: "representation-1"}},
			Capabilities:       []resourcev2.Capability{actions},
		}},
	}, nil
}

func previewConfig() resourcev2.Config[string] {
	return resourcev2.Config[string]{Catalog: previewCatalog}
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
	calls.expect(t, 3)
}

func TestControllerPreviewActionRefusesWhatDeclaresNoPreview(t *testing.T) {
	changed := previewDeclared()[0]
	changed.Description = "A description the plugin changed after the host pinned it."
	pinned := previewDeclared()[0].Clone()
	for _, tc := range []struct {
		name    string
		actions []sdkaction.Descriptor
		action  string
		pin     *sdkaction.Descriptor // The descriptor the caller observed, when it pinned one.
		code    string
	}{
		{"an action that declares none", previewDeclared(), "plain", nil, "UNSUPPORTED"},
		{"an action that is not advertised", previewDeclared(), "other", nil, "UNSUPPORTED"},
		{"an undescribed action", nil, "scale", nil, "UNSUPPORTED"},
		{"a pinned descriptor that changed", []sdkaction.Descriptor{changed}, "scale", &pinned, "RESET_REQUIRED"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls previewCalls
			controller, ctx := previewController(t, &calls, answers(previewAnswer()), tc.actions)
			request := previewRequest(tc.action)
			request.ExpectedDescriptor = tc.pin
			if _, err := controller.PreviewAction(ctx, request); resourcev2.ErrorCode(err) != tc.code {
				t.Fatalf("got %v, want %s", err, tc.code)
			}
			calls.expect(t, 0)
		})
	}
}

// failsToPreview and panicsToPreview are the handlers of a provider that cannot say what a run would change.
func failsToPreview(context.Context, resourcev2.ActionRequest) (sdkaction.Preview, error) {
	return previewAnswer(), resourcev2.NewError("UNAVAILABLE", "The backend is unreachable.")
}

func panicsToPreview(context.Context, resourcev2.ActionRequest) (sdkaction.Preview, error) {
	panic("handler")
}

func TestControllerPreviewActionFailuresAreNeverUnknownOutcomes(t *testing.T) {
	tooLong := sdkaction.Preview{Warnings: []string{strings.Repeat("w", sdkaction.MaxPreviewTextBytes+1)}}
	for _, tc := range []struct {
		name string
		do   previewHandler
		code string
	}{
		{"an error of the handler", failsToPreview, "UNAVAILABLE"},
		{"a preview over its bounds", answers(tooLong), "INTERNAL"},
		{"a panic of the handler", panicsToPreview, "INTERNAL"},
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
	calls.expect(t, 0)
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

// previewedAction is a write action of the scope given that declares a dry run.
func previewedAction(id string, scope sdkaction.Scope) sdkaction.Descriptor {
	return sdkaction.Descriptor{ID: id, Scope: scope, Effect: sdkaction.EffectWrite, Preview: sdkaction.PreviewDryRun}
}

func runsNothing(context.Context, *string, resourcev2.ActionRequest) (resourcev2.Value, error) {
	return resourcev2.Value{Kind: "null"}, nil
}

func previewsNothing(context.Context, *string, resourcev2.ActionRequest) (sdkaction.Preview, error) {
	return sdkaction.Preview{}, nil
}

// requireInvalidRequest fails unless the configuration is refused where the controller is made.
func requireInvalidRequest(t *testing.T, cfg resourcev2.Config[string]) {
	t.Helper()
	if _, err := resourcev2.NewController(cfg); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("got %v, want INVALID_REQUEST", err)
	}
}

// A registration that declares a preview and cannot answer one fails where it is made, with a message, so that a plugin
// author finds it at once: the descriptor would offer a dry run that only a run could answer.
func TestTypeRegistrationThatDeclaresAPreviewNeedsPreviewAction(t *testing.T) {
	cfg := previewConfig()
	declared := []sdkaction.Descriptor{previewedAction("scale", sdkaction.ScopeType)}
	cfg.Registrations = []resourcev2.Registration[string]{{Type: "opaque/type", Actions: declared, Action: runsNothing}}
	requireInvalidRequest(t, cfg)
	cfg.Registrations[0].PreviewAction = previewsNothing
	newPreviewController(t, cfg)
}

func TestConnectionActionsThatDeclareAPreviewNeedPreviewAction(t *testing.T) {
	cfg := previewConfig()
	declared := []sdkaction.Descriptor{previewedAction("sync", sdkaction.ScopeConnection)}
	cfg.ConnectionActions = &resourcev2.ConnectionActionRegistration[string]{Actions: declared, Action: runsNothing}
	requireInvalidRequest(t, cfg)
	cfg.ConnectionActions.PreviewAction = previewsNothing
	newPreviewController(t, cfg)
}

func TestPluginActionsThatDeclareAPreviewNeedPreviewAction(t *testing.T) {
	cfg := previewConfig()
	cfg.PluginActions = &resourcev2.PluginActionRegistration{
		Actions: []sdkaction.Descriptor{previewedAction("sync", sdkaction.ScopePlugin)},
		Action: func(context.Context, resourcev2.ActionRequest) (resourcev2.Value, error) {
			return resourcev2.Value{Kind: "null"}, nil
		},
	}
	requireInvalidRequest(t, cfg)
	var previews atomic.Int32
	cfg.PluginActions.PreviewAction = func(context.Context, resourcev2.ActionRequest) (sdkaction.Preview, error) {
		previews.Add(1)
		return previewAnswer(), nil
	}
	controller := newPreviewController(t, cfg)
	request := resourcev2.ActionRequest{Action: "sync", Input: resourcev2.Value{Kind: "null"}}
	got, err := controller.PreviewAction(t.Context(), request)
	if err != nil || !reflect.DeepEqual(got, previewAnswer()) || previews.Load() != 1 {
		t.Fatalf("plugin action preview = %+v, %v after %d calls", got, err, previews.Load())
	}
}

func TestDynamicRegistrationThatDeclaresAPreviewNeedsPreviewAction(t *testing.T) {
	cfg := previewConfig()
	declared := []sdkaction.Descriptor{previewedAction("scale", sdkaction.ScopeType)}
	resolved := resourcev2.Registration[string]{Type: "opaque/type", Actions: declared, Action: runsNothing}
	cfg.ResolveRegistration = func(
		_ context.Context, _ resourcev2.AccessRoute, typ string,
	) (resourcev2.Registration[string], error) {
		if typ != "opaque/type" {
			return resourcev2.Registration[string]{Type: typ}, nil
		}
		return resolved, nil
	}
	controller := newPreviewController(t, cfg)
	_, err := controller.GetActions(t.Context(), previewRoute(), "opaque/type")
	if resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("got %v, want INVALID_REQUEST", err)
	}
	resolved.PreviewAction = previewsNothing
	if _, err = controller.GetActions(t.Context(), previewRoute(), "opaque/type"); err != nil {
		t.Fatal(err)
	}
}

func TestRegistrationThatDeclaresNoPreviewNeedsNoPreviewAction(t *testing.T) {
	cfg := previewConfig()
	plain := []sdkaction.Descriptor{{ID: "scale", Scope: sdkaction.ScopeType, Effect: sdkaction.EffectWrite}}
	cfg.Registrations = []resourcev2.Registration[string]{{Type: "opaque/type", Actions: plain, Action: runsNothing}}
	newPreviewController(t, cfg)
}
