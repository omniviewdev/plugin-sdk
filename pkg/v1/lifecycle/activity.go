package lifecycle

import (
	"context"
	"errors"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/internal/brokerbind"
	"github.com/omniviewdev/plugin-sdk/pkg/activity"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/activity"
)

type activityBindingServer struct {
	pb.UnimplementedActivityBindingServer
	owner *Server
}

func (s *activityBindingServer) Bind(_ context.Context, req *pb.BindRequest) (*pb.BindResponse, error) {
	owner := s.owner
	owner.mu.Lock()
	defer owner.mu.Unlock()
	if req.GetVersion() != contract.ActivityWire || req.GetBrokerId() == 0 {
		return nil, status.Error(codes.FailedPrecondition, "Unsupported activity binding.")
	}
	if owner.broker == nil || owner.Activities == nil {
		return nil, status.Error(codes.FailedPrecondition, "Activity reporter is unavailable.")
	}
	conn, err := dialHost(owner.broker, req.GetBrokerId())
	if err != nil {
		return nil, status.Error(codes.Unavailable, "Activity reporter is unavailable.")
	}
	if err = owner.Activities.BindHost(conn, req.GetFeatures()); err != nil {
		conn.Close()
		return nil, status.Error(codes.FailedPrecondition, "Activity reporter is already bound.")
	}
	return &pb.BindResponse{Version: contract.ActivityWire}, nil
}

// CancelTask runs the OnCancel of a task this process began with Cancellation, and
// answers whether the task was still running. The host asks only for tasks it was
// told were cancellable.
func (s *activityBindingServer) CancelTask(_ context.Context, req *pb.CancelTaskRequest) (*pb.CancelTaskResponse, error) {
	if req.GetVersion() != contract.ActivityWire {
		return nil, status.Error(codes.FailedPrecondition, "Unsupported activity binding.")
	}
	if req.TaskId == "" {
		return nil, status.Error(codes.InvalidArgument, "Task id is required.")
	}
	owner := s.owner
	owner.mu.Lock()
	reporter := owner.Activities
	owner.mu.Unlock()
	if reporter == nil {
		return nil, status.Error(codes.FailedPrecondition, "Activity reporter is unavailable.")
	}
	return &pb.CancelTaskResponse{Version: contract.ActivityWire, Found: reporter.Cancel(req.GetTaskId())}, nil
}

// CancelTask asks the plugin to cancel a task it reported itself and reports whether
// the plugin still had the task running. A plugin built before SDK v0.35 answers
// Unimplemented: it never begins a cancellable task.
func (c *Client) CancelTask(ctx context.Context, taskID string) (found bool, err error) {
	if c == nil || c.activityClient == nil {
		return false, errors.New("activity broker is unavailable")
	}
	response, err := c.activityClient.CancelTask(ctx, &pb.CancelTaskRequest{
		Version: contract.ActivityWire,
		TaskId:  taskID,
	})
	if err != nil {
		return false, err
	}
	if response.GetVersion() != contract.ActivityWire {
		return false, errors.New("unsupported activity version")
	}
	return response.Found, nil
}

// ServeActivities negotiates a process-scoped reporting backchannel independent of
// delegated host connections. Context bounds negotiation only. Call stop when the
// process retires. An uncertain binding failure requires retiring the process.
// The context must have a deadline: the bind waits for any other bind of the process, and for the plugin's connection.
func (c *Client) ServeActivities(ctx context.Context, reporter activity.Reporter) (stop func(), err error) {
	if c == nil || c.activityClient == nil || c.broker == nil || reporter == nil {
		return nil, errors.New("activity broker is unavailable")
	}
	var mu sync.Mutex
	var once sync.Once
	var server *grpc.Server
	stopped := false
	stop = func() {
		once.Do(func() {
			mu.Lock()
			stopped = true
			current := server
			mu.Unlock()
			if current != nil {
				current.Stop()
			}
		})
	}
	release, err := brokerbind.Lock(ctx, c.broker)
	if err != nil {
		return nil, err
	}
	defer release()
	connected := newArrival()
	id := c.broker.NextId()
	ready := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		c.broker.AcceptAndServe(id, func(options []grpc.ServerOption) *grpc.Server {
			current := grpc.NewServer(append(options, grpc.StatsHandler(connected))...)
			activity.RegisterServer(current, reporter)
			mu.Lock()
			server = current
			alreadyStopped := stopped
			mu.Unlock()
			if alreadyStopped {
				current.Stop()
			}
			close(ready)
			return current
		})
	}()
	select {
	case <-ready:
	case <-done:
		stop()
		return nil, errors.New("activity callback server could not start")
	case <-ctx.Done():
		stop()
		return nil, ctx.Err()
	}
	response, err := c.activityClient.Bind(ctx, &pb.BindRequest{
		Version:  contract.ActivityWire,
		BrokerId: id,
		Features: activity.HostFeatures(reporter),
	})
	if err != nil {
		stop()
		return nil, err
	}
	if response.GetVersion() != contract.ActivityWire {
		stop()
		return nil, errors.New("unsupported activity version")
	}
	if err = connected.wait(ctx, done); err != nil {
		stop()
		return nil, err
	}
	return stop, nil
}
