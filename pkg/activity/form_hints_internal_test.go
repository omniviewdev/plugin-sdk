package activity

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/activity"
)

type payloadCatcher struct {
	pb.UnimplementedActivityReporterServer
	payloads map[string]string
}

func (c *payloadCatcher) Report(_ context.Context, r *pb.ReportRequest) (*pb.ReportResponse, error) {
	c.payloads[r.GetOperation()] = string(r.GetPayload())
	return &pb.ReportResponse{Record: []byte(`{"id":"host-id"}`)}, nil
}

// A report announces nothing about its host, and a host from before the form hints refuses one whose pinned descriptor
// carries them. So no report does.
func TestNoReportCarriesFormHints(t *testing.T) {
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	catcher := &payloadCatcher{payloads: map[string]string{}}
	pb.RegisterActivityReporterServer(server, catcher)
	go func() { _ = server.Serve(listener) }()
	defer server.Stop()
	conn, err := grpc.NewClient("passthrough:///activity", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	binding := &Binding{}
	if err = binding.Bind(conn); err != nil {
		t.Fatal(err)
	}

	pinned := &sdkaction.Descriptor{
		ID: "scale", Label: "Scale", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite, FormState: "read-scale",
		ParamsSchema: &sdkaction.Schema{Properties: map[string]sdkaction.SchemaProperty{
			"force": {Type: sdkaction.SchemaBoolean, Title: "Force it", Default: json.RawMessage(`true`)},
		}},
	}
	presentation := resourcev2.ActivityPresentation{Title: "Scale", Actions: []resourcev2.ActivityAction{{
		ID: "again", Kind: "resource-action", Label: "Again",
		Intent: &resourcev2.ResourceActionIntent{PluginID: "p", Request: resourcev2.ActionRequest{
			Route: resourcev2.AccessRoute{Connection: "c"},
			Reference: resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
				Provider: "test", Authority: "a", Type: "t", ID: "i", Scope: []resourcev2.ScopeEntry{},
			}},
			Action: "scale", Input: resourcev2.Value{Kind: "map"}, ExpectedDescriptor: pinned,
		}},
	}}}
	spec := Spec{Presentation: presentation}
	ctx := context.Background()
	for operation, report := range map[string]func() (Record, error){
		"begin-task": func() (Record, error) { return binding.BeginTask(ctx, BeginTaskRequest{Spec: spec}) },
		"report-task": func() (Record, error) {
			return binding.ReportTask(ctx, ReportTaskRequest{ID: "t", Presentation: presentation})
		},
		"finish-task": func() (Record, error) {
			return binding.FinishTask(ctx, FinishTaskRequest{ID: "t", State: "succeeded", Presentation: &presentation})
		},
		"publish-message": func() (Record, error) { return binding.PublishMessage(ctx, spec) },
		"upsert-alert": func() (Record, error) {
			return binding.UpsertAlert(ctx, AlertRequest{Spec: spec, Key: "k", ObservedAt: "2026-01-02T03:04:05Z"})
		},
	} {
		if _, err = report(); err != nil && catcher.payloads[operation] == "" {
			t.Fatalf("%s: %v", operation, err)
		}
		sent := catcher.payloads[operation]
		if !strings.Contains(sent, `"expectedDescriptor"`) {
			t.Fatalf("%s sent no pin: %s", operation, sent)
		}
		for _, hint := range []string{`"formState"`, "Force it", `"default"`} {
			if strings.Contains(sent, hint) {
				t.Errorf("%s carries %s: %s", operation, hint, sent)
			}
		}
	}
	if pinned.FormState != "read-scale" || pinned.ParamsSchema.Properties["force"].Default == nil {
		t.Fatal("the plugin's own presentation was changed")
	}
}
