package lifecycle

import (
	"context"
	"testing"
	"time"

	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"

	"github.com/omniviewdev/plugin-sdk/pkg/diagnostics"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

func exemplarCtx() context.Context {
	return trace.ContextWithSpanContext(context.Background(), trace.NewSpanContext(trace.SpanContextConfig{
		TraceID:    trace.TraceID{0xab, 1},
		SpanID:     trace.SpanID{0xcd, 2},
		TraceFlags: trace.FlagsSampled,
	}))
}

func v2Server(reg *diagnostics.Registry, budget uint32) *Server {
	state := live.New(privacy.DefaultLevel)
	cfg := live.Config{Generation: 1, Level: privacy.DefaultLevel, DiagMetricBudget: budget, DiagSchemaVersion: 2}
	_, _, _ = state.Apply(cfg, nil)
	return &Server{
		PluginID: "p", Version: "9.9.9", Diagnostics: reg.SnapshotFor,
		StartUnixNano: reg.StartUnixNano(), Telemetry: state,
	}
}

// A host that merges points keeps the exemplar trace ID the plugin sent.
func TestSchema2CarriesExemplarBuildInfoAndRuntime(t *testing.T) {
	reg := diagnostics.NewRegistry()
	h, _ := reg.ExpHistogram("omniview.plugin.self.lat", "ms")
	h.RecordContext(exemplarCtx(), 42, diagnostics.Attr{Key: diagnostics.KeyKindClass, Value: "core"})
	client := dial(t, func(s *grpc.Server) { lifecyclepb.RegisterPluginLifecycleServer(s, v2Server(reg, 0)) })
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	resp, err := client.GetDiagnostics(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	info := resp.GetBuildInfo()
	if resp.GetSchemaVersion() != 2 || info.GetPluginVersion() != "9.9.9" || info.GetSdkVersion() == "" ||
		info.GetGoVersion() == "" {
		t.Fatalf("%+v", resp)
	}
	if len(resp.GetMetrics()) != 1+diagnostics.RuntimeSlots {
		t.Fatalf("metrics=%d", len(resp.GetMetrics()))
	}
	var lat *lifecyclepb.DiagMetric
	for _, m := range resp.GetMetrics() {
		if m.GetName() == "omniview.plugin.self.lat" {
			lat = m
		}
	}
	p := lat.GetPoints()[0]
	ex := p.GetExemplar()
	if p.GetExp() == nil || p.GetAttrs()[0].GetKey() != diagnostics.KeyKindClass || ex.GetTraceId()[0] != 0xab ||
		ex.GetValue() != 42 {
		t.Fatalf("%+v", p)
	}
}

func TestGrantedBudgetLimitsSchema2(t *testing.T) {
	reg := diagnostics.NewRegistry()
	for _, name := range []string{"a", "b", "c", "d"} {
		c, _ := reg.Counter("omniview.plugin.self."+name, "1")
		c.Add(1)
	}
	req := &lifecyclepb.GetDiagnosticsRequest{MaxSchemaVersion: 2}
	resp, err := v2Server(reg, 2).GetDiagnostics(context.Background(), req)
	if err != nil || len(resp.GetMetrics()) != 2+diagnostics.RuntimeSlots || !resp.GetTruncated() {
		t.Fatalf("%+v %v", resp, err)
	}
}

// v1Descriptor returns the lifecycle file as a v1 host knows it: without any
// field, enum value or message added by schema 2.
func v1Descriptor(t *testing.T) protoreflect.MessageDescriptor {
	t.Helper()
	fd := protodesc.ToFileDescriptorProto(lifecyclepb.File_proto_v1_lifecycle_lifecycle_proto)
	fd.Dependency = nil
	var msgs []*descriptorpb.DescriptorProto
	for _, m := range fd.GetMessageType() {
		switch m.GetName() {
		case "GetDiagnosticsResponse", "DiagMetric", "DiagPoint", "DiagAttr":
		default:
			continue
		}
		var fields []*descriptorpb.FieldDescriptorProto
		for _, f := range m.GetField() {
			switch {
			case m.GetName() == "GetDiagnosticsResponse" && f.GetNumber() > 5,
				m.GetName() == "DiagPoint" && f.GetNumber() > 6:
			default:
				fields = append(fields, f)
			}
		}
		m.Field = fields
		msgs = append(msgs, m)
	}
	fd.MessageType, fd.Service = msgs, nil
	fd.EnumType = nil
	for _, m := range msgs { // enums become plain int32 for the stand-in decoder
		for _, f := range m.GetField() {
			if f.GetType() == descriptorpb.FieldDescriptorProto_TYPE_ENUM {
				f.Type, f.TypeName = descriptorpb.FieldDescriptorProto_TYPE_INT32.Enum(), nil
			}
		}
	}
	file, err := protodesc.NewFile(fd, nil)
	if err != nil {
		t.Fatal(err)
	}
	return file.Messages().ByName("GetDiagnosticsResponse")
}

// A v1 host parses both payloads. The v1 payload is also free of anything new.
func TestV1HostParsesResponses(t *testing.T) {
	desc := v1Descriptor(t)
	reg := diagnostics.NewRegistry()
	h, _ := reg.ExpHistogram("omniview.plugin.self.lat", "By")
	h.RecordContext(exemplarCtx(), 7)
	h.RecordContext(exemplarCtx(), 8, diagnostics.Attr{Key: diagnostics.KeyReasonClass, Value: "timeout"})
	srv := v2Server(reg, 0)
	for _, ask := range []uint32{0, 1, 2} {
		resp, err := srv.GetDiagnostics(context.Background(), &lifecyclepb.GetDiagnosticsRequest{MaxSchemaVersion: ask})
		if err != nil {
			t.Fatal(err)
		}
		wire, err := proto.Marshal(resp)
		if err != nil {
			t.Fatal(err)
		}
		msg := dynamicpb.NewMessage(desc)
		if err = proto.Unmarshal(wire, msg); err != nil {
			t.Fatalf("ask=%d: %v", ask, err)
		}
		metrics := msg.Get(desc.Fields().ByName("metrics")).List()
		if ask <= 1 {
			if len(msg.GetUnknown()) != 0 || metrics.Len() != 1 {
				t.Fatalf("ask=%d: v1 payload has schema 2 content (unknown=%d metrics=%d)",
					ask, len(msg.GetUnknown()), metrics.Len())
			}
			metric := metrics.Get(0).Message()
			point := metric.Get(metric.Descriptor().Fields().ByName("points")).List().Get(0).Message()
			if point.Get(point.Descriptor().Fields().ByName("bounds")).List().Len() == 0 || len(point.GetUnknown()) != 0 {
				t.Fatal("v1 point lacks explicit bounds")
			}
		}
	}
}
