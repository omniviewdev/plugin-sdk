// Package simple is a whole plugin for a REST store that names its own objects and has no revisions, keys or jobs.
package simple

import (
	"context"
	"errors"

	sdk "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

var form = sdk.Representation{ID: "native", Revision: "1"} //nolint:gochecknoglobals // A value, read-only.

func record(ref sdk.ResourceReference, i Item) sdk.Record {
	text := sdk.Value{Kind: "string", String: i.Text}
	return sdk.Record{
		Reference:      ref,
		Body:           sdk.Value{Kind: "map", Map: map[string]sdk.Value{"text": text}},
		Representation: form,
		Coverage:       sdk.Coverage{Kind: "complete"},
	}
}

// told makes proof of what the store answers. Any other error stays silence: nobody knows what became of the write.
func told(err error) error {
	if errors.Is(err, ErrRefused) || errors.Is(err, ErrNotFound) {
		return sdk.Refuse("INVALID_REQUEST", err.Error())
	}
	return err
}

func Config(store Client) sdk.Config[Client] {
	can := func(op sdk.Operation) sdk.Capability { return sdk.Capability{Operation: op, Scope: sdk.QueryScope{}} }
	return sdk.Config[Client]{
		Catalog: func(context.Context, sdk.CatalogRequest) (sdk.Catalog, error) {
			return sdk.Catalog{
				Provider: "simple",
				Revision: "1",
				Coverage: sdk.Coverage{Kind: "complete"},
				Types: []sdk.ResourceType{{
					Type: "note", DisplayName: "Note", Representations: []sdk.Representation{form}, DefaultRepresentation: "native",
					Capabilities: []sdk.Capability{
						can(sdk.OperationGet),
						can(sdk.OperationCreate),
						can(sdk.OperationDelete),
					},
				}},
			}, nil
		},
		Lifecycle: &sdk.Lifecycle[Client]{
			LoadConnections: func(context.Context) ([]types.Connection, error) { return []types.Connection{{ID: "one"}}, nil },
			CreateClient:    func(context.Context, types.Connection) (*Client, error) { return &store, nil },
			DestroyClient:   func(context.Context, *Client) error { return nil },
		},
		Registrations: []sdk.Registration[Client]{{
			Type: "note",
			Get: func(ctx context.Context, c *Client, r sdk.GetRequest) (sdk.Record, error) {
				i, err := (*c).Get(ctx, r.Reference.Address.ID)
				if errors.Is(err, ErrNotFound) {
					err = sdk.NewError("NOT_FOUND", err.Error())
				}
				return record(r.Reference, i), err
			},
			CreateFacts: sdk.CreateFacts{
				Naming:      sdk.NamedByBackend,
				Overwrites:  sdk.No,
				AnswersOnce: sdk.No,
				Effects:     sdk.NoEffects(),
			},
			Create: func(ctx context.Context, c *Client, r sdk.WriteRequest) (sdk.RunReport, error) {
				i, err := (*c).Post(ctx, r.Input.Map["text"].String)
				return sdk.Stored(record(sdk.ResourceReference{Address: sdk.ResourceAddress{ID: i.ID}}, i)), told(err)
			},
			// Only deletes are declared.
			Mutate: func(ctx context.Context, c *Client, r sdk.MutationRequest) (sdk.Record, error) {
				return record(r.Reference, Item{}), told((*c).Delete(ctx, r.Reference.Address.ID))
			},
		}},
	}
}
