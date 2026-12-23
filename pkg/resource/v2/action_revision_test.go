package resourcev2_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func TestARequestCarriesAnExpectedRevision(t *testing.T) {
	request := previewRequest("scale")
	request.ExpectedRevision = new("41")
	require.NoError(t, resourcev2.ValidateActionRequest(request))

	raw, err := json.Marshal(request)
	require.NoError(t, err)
	var fromJSON resourcev2.ActionRequest
	require.NoError(t, json.Unmarshal(raw, &fromJSON))
	require.Equal(t, "41", *fromJSON.ExpectedRevision)

	wire, err := resourcev2.ToProtoActionRequest(request)
	require.NoError(t, err)
	fromWire, err := resourcev2.FromProtoActionRequest(wire)
	require.NoError(t, err)
	require.Equal(t, "41", *fromWire.ExpectedRevision)

	for _, bad := range []string{"", "a\tb", strings.Repeat("r", sdkaction.MaxRevisionBytes+1)} {
		request.ExpectedRevision = &bad
		require.Error(t, resourcev2.ValidateActionRequest(request), "%q", bad)
		_, err = resourcev2.ToProtoActionRequest(request)
		require.Error(t, err)
	}
}

// A revision over the limit is over a budget, as the wire says of it; one that is no revision is an invalid request.
func TestAnOversizedExpectedRevisionIsAResourceLimit(t *testing.T) {
	for code, revision := range map[string]string{
		"RESOURCE_LIMIT":  strings.Repeat("r", sdkaction.MaxRevisionBytes+1),
		"INVALID_REQUEST": "a\tb",
	} {
		request := previewRequest("scale")
		request.ExpectedRevision = &revision
		var refused *resourcev2.ResourceOperationError
		require.ErrorAs(t, resourcev2.ValidateActionRequest(request), &refused)
		require.Equal(t, code, refused.Code)
	}
}

// revisionController is a controller of one type whose writes are pinned to a revision, or not.
func revisionController(
	t *testing.T, pins bool, seen *[]string,
) (*resourcev2.Controller[string], context.Context) {
	t.Helper()
	note := func(request resourcev2.ActionRequest) {
		revision := "none"
		if request.ExpectedRevision != nil {
			revision = *request.ExpectedRevision
		}
		*seen = append(*seen, revision)
	}
	cfg := previewConfig()
	cfg.Registrations = []resourcev2.Registration[string]{{
		Type: "opaque/type", Actions: previewDeclared(), PinsRevision: pins,
		Action: func(_ context.Context, _ *string, request resourcev2.ActionRequest) (resourcev2.Value, error) {
			note(request)
			return resourcev2.Value{Kind: "null"}, nil
		},
		PreviewAction: func(_ context.Context, _ *string, request resourcev2.ActionRequest) (sdkaction.Preview, error) {
			note(request)
			return previewAnswer(), nil
		},
	}}
	controller := newPreviewController(t, cfg)
	catalog, err := controller.Catalog(t.Context(), resourcev2.CatalogRequest{Route: previewRoute()})
	require.NoError(t, err)
	return controller, resourcev2.WithCatalogRevision(t.Context(), catalog.Revision)
}

// A controller states the trait when a type pins, and a type that does not is never run against a revision: its handler
// would not look at it.
func TestAControllerRunsAgainstARevisionOnlyATypeThatPins(t *testing.T) {
	var seen []string
	controller, ctx := revisionController(t, true, &seen)
	features, err := controller.Features(ctx)
	require.NoError(t, err)
	require.True(t, features.Has(resourcev2.FeatureActionRevision))
	request := previewRequest("scale")
	request.ExpectedRevision = new("41")
	_, err = controller.PreviewAction(ctx, request)
	require.NoError(t, err)
	_, err = controller.Action(ctx, request)
	require.NoError(t, err)
	require.Equal(t, []string{"41", "41"}, seen)

	seen = nil
	controller, ctx = revisionController(t, false, &seen)
	features, err = controller.Features(ctx)
	require.NoError(t, err)
	require.False(t, features.Has(resourcev2.FeatureActionRevision))
	_, err = controller.PreviewAction(ctx, request)
	require.Equal(t, "UNSUPPORTED", resourcev2.ErrorCode(err))
	_, err = controller.Action(ctx, request)
	require.Equal(t, "UNSUPPORTED", resourcev2.ErrorCode(err))
	require.Empty(t, seen)
}

// A preview of a type that does not pin carries no revision, whatever its handler set: a host would take it for one
// that a run can be held to.
func TestATypeThatDoesNotPinAnswersNoRevision(t *testing.T) {
	cfg := previewConfig()
	cfg.Registrations = []resourcev2.Registration[string]{{
		Type: "opaque/type", Actions: previewDeclared(),
		Action: func(context.Context, *string, resourcev2.ActionRequest) (resourcev2.Value, error) {
			return resourcev2.Value{Kind: "null"}, nil
		},
		PreviewAction: func(context.Context, *string, resourcev2.ActionRequest) (sdkaction.Preview, error) {
			answer := previewAnswer()
			answer.Revision = "41"
			return answer, nil
		},
	}}
	controller := newPreviewController(t, cfg)
	catalog, err := controller.Catalog(t.Context(), resourcev2.CatalogRequest{Route: previewRoute()})
	require.NoError(t, err)
	preview, err := controller.PreviewAction(
		resourcev2.WithCatalogRevision(t.Context(), catalog.Revision), previewRequest("scale"))
	require.NoError(t, err)
	require.Empty(t, preview.Revision)
}

// A provider whose registrations all come from a resolver says so itself, as for provider access.
func TestADynamicControllerStatesThatItPins(t *testing.T) {
	resolver := func(context.Context, resourcev2.AccessRoute, string) (resourcev2.Registration[string], error) {
		return resourcev2.Registration[string]{}, nil
	}
	cfg := previewConfig()
	cfg.ResolveRegistration, cfg.DynamicActionRevision = resolver, true
	features, err := newPreviewController(t, cfg).Features(t.Context())
	require.NoError(t, err)
	require.True(t, features.Has(resourcev2.FeatureActionRevision))

	cfg.ResolveRegistration = nil
	_, err = resourcev2.NewController(cfg)
	require.Error(t, err)
}
