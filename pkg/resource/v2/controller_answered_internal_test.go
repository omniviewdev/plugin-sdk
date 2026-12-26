package resourcev2

import (
	"context"
	"errors"
	"testing"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

// The catalog moves while a handler runs, as when a type is added to a cluster. What the handler answered of a
// write or of an action stands; a dry run and a read are of the catalog that admitted them.
func TestAnAnsweredWriteKeepsItsOutcomeWhenTheCatalogMoves(t *testing.T) {
	var revision string
	var answer error
	moves := func() error {
		revision = "catalog-2"
		return answer
	}
	probe := &dryRunProbe{}
	cfg := dryRunConfig(probe,
		Capability{Operation: OperationMutationUpdate, Scope: QueryScope{}, DryRun: true, Patch: true},
		Capability{Operation: OperationDelete, Scope: QueryScope{}},
		Capability{Operation: OperationAction, Scope: QueryScope{}},
		Capability{Operation: OperationGet, Scope: QueryScope{}},
	)
	catalog := cfg.Catalog
	cfg.Catalog = func(ctx context.Context, request CatalogRequest) (Catalog, error) {
		out, err := catalog(ctx, request)
		out.Revision = revision
		return out, err
	}
	stored := func(reference ResourceReference) Record {
		return Record{
			Reference: reference, Body: Value{Kind: "map", Map: map[string]Value{}},
			Representation: controllerRepresentation(), Coverage: Coverage{Kind: "complete", Paths: []string{}},
		}
	}
	mutate := func(_ context.Context, _ *string, request MutationRequest) (Record, error) {
		return stored(request.Reference), moves()
	}
	registration := &cfg.Registrations[0]
	registration.Mutate, registration.MutateDryRun, registration.MutatePatch = mutate, mutate, mutate
	registration.Get = func(_ context.Context, _ *string, request GetRequest) (Record, error) {
		return stored(request.Reference), moves()
	}
	registration.Actions = []sdkaction.Descriptor{
		{ID: "finite", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite},
	}
	registration.Action = func(context.Context, *string, ActionRequest) (Value, error) {
		return Value{Kind: "null"}, moves()
	}
	c := newTestController(t, cfg)

	patch := dryRunRequest("update", false)
	patch.Input, patch.Patch = Value{}, []FieldChange{{Path: FieldPath{"name"}, Remove: true}}
	calls := map[string]func(context.Context) error{
		"update": func(ctx context.Context) error { _, err := c.Mutate(ctx, dryRunRequest("update", false)); return err },
		"delete": func(ctx context.Context) error { _, err := c.Mutate(ctx, dryRunRequest("delete", false)); return err },
		"patch":  func(ctx context.Context) error { _, err := c.MutatePatch(ctx, patch); return err },
		"action": func(ctx context.Context) error { _, err := c.Action(ctx, laneRequest("finite")); return err },
	}
	run := func(call func(context.Context) error, answered error) error {
		revision, answer = "catalog-1", answered
		return call(acceptedControllerContext(context.Background(), t, c))
	}
	refusal := NewError("FORBIDDEN", "Not allowed.")
	for name, call := range calls {
		t.Run(name, func(t *testing.T) {
			if err := run(call, nil); err != nil {
				t.Fatalf("an answered write: %v (%s)", err, ErrorCode(err))
			}
			if err := run(call, refusal); ErrorCode(err) != "FORBIDDEN" || actionoutcome.IsUnknown(err) {
				t.Fatalf("an answered refusal: %v (unknown %v)", err, actionoutcome.IsUnknown(err))
			}
			if err := run(call, actionoutcome.MarkUnknown(errors.New("lost"))); !actionoutcome.IsUnknown(err) {
				t.Fatalf("an unknown outcome: %v", err)
			}
		})
	}
	fenced := map[string]func(context.Context) error{
		"dry run": func(ctx context.Context) error {
			_, err := c.MutateDryRun(ctx, dryRunRequest("update", true))
			return err
		},
		"read": func(ctx context.Context) error {
			of := dryRunRequest("update", false)
			_, err := c.Get(ctx, GetRequest{
				Route: of.Route, Reference: of.Reference, Representation: controllerRepresentation().ID,
			})
			return err
		},
	}
	for name, call := range fenced {
		t.Run(name, func(t *testing.T) {
			if err := run(call, nil); ErrorCode(err) != "RESET_REQUIRED" {
				t.Fatalf("got %v, want RESET_REQUIRED", err)
			}
		})
	}
}
