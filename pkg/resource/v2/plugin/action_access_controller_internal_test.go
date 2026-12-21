package plugin

import (
	"context"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// A handler that answers more than it was asked loses the extras, and a valid denial beside them reaches the host.
func TestControllerKeepsAValidDenialBesideUnsolicitedAnswers(t *testing.T) {
	base := &nativeOnlyActionProvider{}
	controller, err := resourcev2.NewController(resourcev2.Config[string]{
		Catalog: base.Catalog,
		Registrations: []resourcev2.Registration[string]{{
			Type:    "opaque/type",
			Actions: accessDescriptors()["opaque/type"],
			Action: func(context.Context, *string, resourcev2.ActionRequest) (resourcev2.Value, error) {
				return resourcev2.Value{Kind: "null"}, nil
			},
			ActionAccess: func(context.Context, *string, resourcev2.ActionAccessRequest) ([]resourcev2.ActionAccess, error) {
				return []resourcev2.ActionAccess{
					{Action: "ghost", State: "not a state"},
					{Action: "drop", State: resourcev2.AccessDenied, Reason: "Not for you."},
				}, nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close() })
	c := NewClient(pipe(t, serverOf(controller)))
	ctx := acceptedCatalogContext(t.Context(), t, c, testGet().Route)
	got, err := c.ActionAccess(ctx, instanceAccessRequest("drop"))
	if err != nil || len(got) != 1 || got[0].State != resourcev2.AccessDenied || got[0].Reason != "Not for you." {
		t.Fatalf("ActionAccess = %+v, %v", got, err)
	}
}
