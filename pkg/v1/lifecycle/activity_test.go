package lifecycle

import (
	"context"
	"net"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"

	"github.com/omniviewdev/plugin-sdk/pkg/activity"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/activity"
)

func TestActivityNegotiationRejectsUnsupportedAndUnavailableBindings(t *testing.T) {
	server := &activityBindingServer{owner: &Server{Activities: &activity.Binding{}}}
	for _, request := range []*pb.BindRequest{
		{Version: contract.ActivityWire + 1, BrokerId: 1},
		{Version: contract.ActivityWire, BrokerId: 0},
		{Version: contract.ActivityWire, BrokerId: 1},
	} {
		if _, err := server.Bind(context.Background(), request); status.Code(err) != codes.FailedPrecondition {
			t.Fatalf("unexpected binding result: %v", err)
		}
	}
}

func TestActivityCallbacksRequireProcessBroker(t *testing.T) {
	var client *Client
	if stop, err := client.ServeActivities(context.Background(), &activity.Binding{}); err == nil || stop != nil {
		t.Fatal("uninitialized lifecycle admitted callback server")
	}
}

// activityPair serves an activityBindingServer owned by owner and returns its client.
func activityPair(t *testing.T, owner *Server) pb.ActivityBindingClient {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	pb.RegisterActivityBindingServer(server, &activityBindingServer{owner: owner})
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient(
		"passthrough:///activity",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	return pb.NewActivityBindingClient(conn)
}

type beginReporter struct{ activity.Reporter }

func (beginReporter) BeginTask(context.Context, activity.BeginTaskRequest) (activity.Record, error) {
	return activity.Record{ID: "task-1"}, nil
}

func (beginReporter) FinishTask(context.Context, activity.FinishTaskRequest) (activity.Record, error) {
	return activity.Record{ID: "task-1"}, nil
}

// reportingBinding returns a Binding whose reports reach beginReporter.
func reportingBinding(t *testing.T) *activity.Binding {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	activity.RegisterServer(server, beginReporter{})
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient(
		"passthrough:///reporter",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
	)
	if err != nil {
		t.Fatal(err)
	}
	binding := &activity.Binding{}
	if err := binding.Bind(conn); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { binding.Close() })
	return binding
}

func TestCancelTaskRunsOnCancelAndAnswersFound(t *testing.T) {
	binding := reportingBinding(t)
	ran := make(chan struct{}, 4)
	if _, err := binding.BeginTask(context.Background(), activity.BeginTaskRequest{
		Spec:         activity.Spec{Presentation: resourcev2.ActivityPresentation{Title: "Restart"}},
		Cancellation: "stop",
		OnCancel:     func() { ran <- struct{}{} },
	}); err != nil {
		t.Fatal(err)
	}
	client := activityPair(t, &Server{Activities: binding})

	response, err := client.CancelTask(context.Background(),
		&pb.CancelTaskRequest{Version: contract.ActivityWire, TaskId: "task-1"})
	if err != nil || !response.GetFound() || response.GetVersion() != contract.ActivityWire {
		t.Fatalf("cancel of a live task: %v %v", response, err)
	}
	select {
	case <-ran:
	case <-time.After(5 * time.Second):
		t.Fatal("OnCancel never ran")
	}
	response, err = client.CancelTask(context.Background(),
		&pb.CancelTaskRequest{Version: contract.ActivityWire, TaskId: "unknown"})
	if err != nil || response.Found {
		t.Fatalf("cancel of an unknown task: %v %v", response, err)
	}
	if _, err := binding.FinishTask(context.Background(), activity.FinishTaskRequest{ID: "task-1", State: "cancelled"}); err != nil {
		t.Fatal(err)
	}
	response, err = client.CancelTask(context.Background(),
		&pb.CancelTaskRequest{Version: contract.ActivityWire, TaskId: "task-1"})
	if err != nil || response.Found {
		t.Fatalf("cancel after FinishTask: %v %v", response, err)
	}
}

func TestCancelTaskRefusesBadRequests(t *testing.T) {
	bound := activityPair(t, &Server{Activities: &activity.Binding{}})
	unbound := activityPair(t, &Server{})
	for name, call := range map[string]struct {
		client pb.ActivityBindingClient
		req    *pb.CancelTaskRequest
		code   codes.Code
	}{
		"version": {
			bound, &pb.CancelTaskRequest{Version: contract.ActivityWire + 1, TaskId: "t"}, codes.FailedPrecondition,
		},
		"empty id": {bound, &pb.CancelTaskRequest{Version: contract.ActivityWire}, codes.InvalidArgument},
		"no reporter": {
			unbound, &pb.CancelTaskRequest{Version: contract.ActivityWire, TaskId: "t"}, codes.FailedPrecondition,
		},
	} {
		if _, err := call.client.CancelTask(context.Background(), call.req); status.Code(err) != call.code {
			t.Fatalf("%s: got %v, want %v", name, err, call.code)
		}
	}
}

func TestClientCancelTask(t *testing.T) {
	binding := reportingBinding(t)
	if _, err := binding.BeginTask(context.Background(), activity.BeginTaskRequest{
		Spec:         activity.Spec{Presentation: resourcev2.ActivityPresentation{Title: "Restart"}},
		Cancellation: "detach",
		OnCancel:     func() {},
	}); err != nil {
		t.Fatal(err)
	}
	client := &Client{activityClient: activityPair(t, &Server{Activities: binding})}
	if found, err := client.CancelTask(context.Background(), "task-1"); err != nil || !found {
		t.Fatalf("cancel of a live task: %v %v", found, err)
	}
	if found, err := client.CancelTask(context.Background(), "unknown"); err != nil || found {
		t.Fatalf("cancel of an unknown task: %v %v", found, err)
	}
	var uninitialized *Client
	if _, err := uninitialized.CancelTask(context.Background(), "task-1"); err == nil {
		t.Fatal("an uninitialized client cancelled")
	}
	if _, err := (&Client{}).CancelTask(context.Background(), "task-1"); err == nil {
		t.Fatal("a client without the activity service cancelled")
	}
}

// An old plugin does not serve CancelTask: the client reports Unimplemented, which the
// host reads as "this plugin never begins a cancellable task".
func TestClientCancelTaskReportsOldPlugin(t *testing.T) {
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	go server.Serve(listener)
	t.Cleanup(server.Stop)
	conn, err := grpc.NewClient(
		"passthrough:///old",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	client := &Client{activityClient: pb.NewActivityBindingClient(conn)}
	if _, err := client.CancelTask(context.Background(), "task-1"); status.Code(err) != codes.Unimplemented {
		t.Fatalf("got %v, want Unimplemented", err)
	}
}
