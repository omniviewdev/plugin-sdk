package plugin

import (
	"context"
	"testing"

	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

type schemaActionProvider struct {
	streamProvider

	descriptor sdkaction.Descriptor
	called     bool
}

func (p *schemaActionProvider) GetActions(
	context.Context,
	resourcev2.AccessRoute,
	string,
) ([]sdkaction.Descriptor, error) {
	return []sdkaction.Descriptor{p.descriptor}, nil
}

func (p *schemaActionProvider) Action(context.Context, resourcev2.ActionRequest) (resourcev2.Value, error) {
	p.called = true
	return resourcev2.Value{Kind: "string", String: "invalid object output"}, nil
}

func TestActionTransportRejectsDeclaredSchemaViolations(t *testing.T) {
	for _, streaming := range []bool{false, true} {
		t.Run(map[bool]string{false: "finite", true: "streaming"}[streaming], func(t *testing.T) {
			p := &schemaActionProvider{
				descriptor: sdkaction.Descriptor{
					ID:           "test",
					Scope:        sdkaction.ScopeInstance,
					Effect:       sdkaction.EffectRead,
					Streaming:    streaming,
					OutputSchema: (&sdkaction.Schema{}).Ptr(),
				},
			}
			server := grpc.NewServer()
			RegisterServer(server, p)
			client := NewClient(pipe(t, server))
			input := actionInput()
			ctx := acceptedCatalogContext(context.Background(), t, client, input.Route)
			var err error
			if streaming {
				err = client.StreamAction(ctx, input, make(chan sdkaction.Event[resourcev2.Value, resourcev2.ResourceOperationError, resourcev2.ActivityPresentation], 8))
			} else {
				_, err = client.Action(ctx, input)
			}
			want := "INTERNAL"
			if streaming {
				want = "INVALID_REQUEST"
			}
			if resourcev2.ErrorCode(err) != want || !actionoutcome.IsUnknown(err) {
				t.Fatalf("invalid output = %v, want %s and unknown outcome", err, want)
			}
		})
	}
}

func TestActionTransportValidatesInputBeforeNativeWork(t *testing.T) {
	p := &schemaActionProvider{
		descriptor: sdkaction.Descriptor{
			ID:           "test",
			Scope:        sdkaction.ScopeInstance,
			Effect:       sdkaction.EffectRead,
			ParamsSchema: (&sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{"required": {Type: sdkaction.SchemaString}}, Required: []string{"required"}}).Ptr(),
		},
	}
	server := grpc.NewServer()
	RegisterServer(server, p)
	client := NewClient(pipe(t, server))
	input := actionInput()
	_, err := client.Action(acceptedCatalogContext(context.Background(), t, client, input.Route), input)
	if err == nil || p.called {
		t.Fatalf("invalid input reached native work: called=%v err=%v", p.called, err)
	}
}
