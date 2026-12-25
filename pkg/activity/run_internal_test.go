package activity

import (
	"context"
	"encoding/json"
	"net"
	"reflect"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/activity"
)

// wireHost answers every report and keeps the bytes of the last.
type wireHost struct {
	pb.UnimplementedActivityReporterServer
	payload []byte
}

func (h *wireHost) Report(_ context.Context, in *pb.ReportRequest) (*pb.ReportResponse, error) {
	h.payload = in.GetPayload()
	return &pb.ReportResponse{Record: []byte(`{"id":"host-id"}`)}, nil
}

func boundTo(t *testing.T, features []string, register func(*grpc.Server)) *Binding {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	register(server)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient("passthrough:///activity", grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	if err != nil {
		t.Fatal(err)
	}
	binding := &Binding{}
	if err = binding.BindHost(conn, features); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = binding.Close() })
	return binding
}

func importing() resourcev2.ActivityPresentation {
	return resourcev2.ActivityPresentation{Title: "Import orders.csv", Run: &resourcev2.ActivityRun{
		Phases: []resourcev2.ActivityPhase{{ID: "read", Title: "Read", State: resourcev2.ActivityRunning}},
		Items: []resourcev2.ActivityItem{
			{ID: "812", Title: "Row 812", State: resourcev2.ActivityFailed, Message: "No such date"},
		},
		Log: []string{"812 rows read"},
	}}
}

// A host from before the member refuses a whole report that carries it, so it is sent the report without.
func TestTheRunIsSentOnlyToAHostThatNamedIt(t *testing.T) {
	for name, tc := range map[string]struct {
		features []string
		want     bool
	}{
		"an older host":               {nil, false},
		"a host with another feature": {[]string{"activityRuns"}, false},
		"this SDK's host":             {HostFeatures(keepingReporter{}), true},
	} {
		t.Run(name, func(t *testing.T) {
			host := &wireHost{}
			binding := boundTo(t, tc.features, func(s *grpc.Server) { pb.RegisterActivityReporterServer(s, host) })
			p := importing()
			for _, call := range []func() (Record, error){
				func() (Record, error) {
					return binding.BeginTask(t.Context(), BeginTaskRequest{Spec: Spec{Presentation: p}})
				},
				func() (Record, error) {
					return binding.ReportTask(t.Context(), ReportTaskRequest{ID: "a", Presentation: p})
				},
				func() (Record, error) {
					return binding.FinishTask(t.Context(), FinishTaskRequest{ID: "a", State: "failed", Presentation: &p})
				},
				func() (Record, error) { return binding.PublishMessage(t.Context(), Spec{Presentation: p}) },
				func() (Record, error) {
					alert := AlertRequest{Spec: Spec{Presentation: p}, Key: "k", ObservedAt: "2026-12-25T00:00:00Z"}
					return binding.UpsertAlert(t.Context(), alert)
				},
			} {
				if _, err := call(); err != nil {
					t.Fatal(err)
				}
				if got := strings.Contains(string(host.payload), `"run"`); got != tc.want ||
					!strings.Contains(string(host.payload), "Import orders.csv") {
					t.Fatalf("sent %s", host.payload)
				}
			}
			if !reflect.DeepEqual(p, importing()) {
				t.Fatal("the producer's presentation was changed")
			}
		})
	}
}

// Rows are data: ten thousand of them are cut, and the report is not refused.
func TestALongRunIsCutAndNotRefused(t *testing.T) {
	host := &wireHost{}
	features := HostFeatures(keepingReporter{})
	binding := boundTo(t, features, func(s *grpc.Server) { pb.RegisterActivityReporterServer(s, host) })
	p := importing()
	for i := range 10000 {
		p.Run.Items = append(
			p.Run.Items,
			resourcev2.ActivityItem{
				ID:    strings.Repeat("x", 100) + string(rune('a'+i%26)) + strings.Repeat("y", i%50),
				Title: "row\n",
				State: resourcev2.ActivityDone,
			},
		)
	}
	if _, err := binding.ReportTask(t.Context(), ReportTaskRequest{ID: "a", Presentation: p}); err != nil {
		t.Fatal(err)
	}
	var sent ReportTaskRequest
	if err := json.Unmarshal(host.payload, &sent); err != nil {
		t.Fatal(err)
	}
	if n := len(sent.Presentation.Run.Items); n == 0 || n > resourcev2.MaxActivityItems ||
		sent.Presentation.Run.Items[0].ID != "812" {
		t.Fatalf("%d items sent", n)
	}
}

type echoReporter struct{ Reporter }

func (echoReporter) BeginTask(_ context.Context, v BeginTaskRequest) (Record, error) {
	return Record{ID: "host-id", Presentation: v.Presentation}, nil
}

// The SDK of a plugin refuses a reply with a member it does not know, and the newest host can meet the oldest plugin.
func TestTheReplyNeverCarriesTheRun(t *testing.T) {
	features := HostFeatures(keepingReporter{})
	binding := boundTo(t, features, func(s *grpc.Server) { RegisterServer(s, keepingReporter{}) })
	record, err := binding.BeginTask(t.Context(), BeginTaskRequest{Spec: Spec{Presentation: importing()}})
	if err != nil || record.Presentation.Title == "" || record.Presentation.Run != nil {
		t.Fatalf("%+v, %v", record.Presentation, err)
	}
}

type keepingReporter struct{ echoReporter }

func (keepingReporter) KeepsActivityRuns() {}

type seenReporter struct {
	Reporter
	seen []*resourcev2.ActivityRun
}

func (r *seenReporter) saw(p resourcev2.ActivityPresentation) (Record, error) {
	r.seen = append(r.seen, p.Run)
	return Record{ID: "host-id"}, nil
}

func (r *seenReporter) BeginTask(_ context.Context, v BeginTaskRequest) (Record, error) {
	return r.saw(v.Presentation)
}

func (r *seenReporter) ReportTask(_ context.Context, v ReportTaskRequest) (Record, error) {
	return r.saw(v.Presentation)
}

func (r *seenReporter) FinishTask(_ context.Context, v FinishTaskRequest) (Record, error) {
	return r.saw(*v.Presentation)
}

func (r *seenReporter) PublishMessage(_ context.Context, v Spec) (Record, error) {
	return r.saw(v.Presentation)
}

func (r *seenReporter) UpsertAlert(_ context.Context, v AlertRequest) (Record, error) {
	return r.saw(v.Presentation)
}

type keepingSeenReporter struct{ *seenReporter }

func (keepingSeenReporter) KeepsActivityRuns() {}

// A host that only raises its SDK says nothing of runs, and is given none by a plugin that sends one all the same. A
// run that nobody asked for does not cost the report either, whatever is in it.
//
//nolint:gocognit // Every operation for every kind of host.
func TestARunReachesOnlyAReporterThatKeepsRuns(t *testing.T) {
	silent, keeping := &seenReporter{}, &seenReporter{}
	if got := HostFeatures(silent); len(got) != 0 {
		t.Fatalf("a host that said nothing announces %v", got)
	}
	bad := importing()
	bad.Run.Phases[0].State = "a later one"
	for _, tc := range []struct {
		reporter Reporter
		seen     *seenReporter
		p        resourcev2.ActivityPresentation
		want     bool
	}{
		{silent, silent, importing(), false},
		{silent, silent, bad, false},
		{keepingSeenReporter{keeping}, keeping, importing(), true},
		{keepingSeenReporter{keeping}, keeping, bad, true},
	} {
		server := &reporterServer{reporter: tc.reporter}
		tc.seen.seen = nil
		requests := map[string]any{
			"begin-task": BeginTaskRequest{Spec: Spec{Presentation: tc.p}}, "publish-message": Spec{Presentation: tc.p},
			"report-task":  ReportTaskRequest{ID: "a", Presentation: tc.p},
			"finish-task":  FinishTaskRequest{ID: "a", State: "failed", Presentation: &tc.p},
			"upsert-alert": AlertRequest{Spec: Spec{Presentation: tc.p}, Key: "k", ObservedAt: "2026-12-25T00:00:00Z"},
		}
		for operation, request := range requests {
			payload, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			_, err = server.Report(t.Context(), &pb.ReportRequest{
				Version: contract.ActivityWire, Operation: operation, Payload: payload,
			})
			if err != nil {
				t.Fatalf("%s: %v", operation, err)
			}
		}
		if len(tc.seen.seen) != len(requests) {
			t.Fatalf("the host was called %d times", len(tc.seen.seen))
		}
		for _, run := range tc.seen.seen {
			if (run != nil) != tc.want {
				t.Fatalf("the host was given %+v", run)
			}
			if tc.want && tc.p.Run == bad.Run && run.Phases[0].State != resourcev2.ActivityUnknown {
				t.Fatalf("the host was given the state %q", run.Phases[0].State)
			}
		}
	}
}
