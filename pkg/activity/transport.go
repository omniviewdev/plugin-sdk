package activity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime/debug"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/internal/obs"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/activity"
)

// Requests reserve room for independently persisted source and presentation data.
// Responses also include host identity, timestamps, task/alert state, and visibility.
const (
	maxRequestBytes  = 262144
	maxResponseBytes = 1048576
)

var ErrUnavailable = errors.New("activity reporter is unavailable")

// Binding owns exactly one callback connection for the plugin process lifetime.
// It does not use delegated host connection grants or caller-supplied identity.
type Binding struct {
	mu    sync.RWMutex
	conn  *grpc.ClientConn
	bound bool
	runs  bool

	// cancels holds each cancellable task's OnCancel, wrapped to run once, by task id.
	cancelMu sync.Mutex
	cancels  map[string]func()
}

func (b *Binding) Bind(conn *grpc.ClientConn) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.bound || conn == nil {
		return ErrUnavailable
	}
	b.conn = conn
	b.bound = true
	return nil
}

func (b *Binding) Close() error {
	b.mu.Lock()
	conn := b.conn
	b.conn = nil
	b.bound = true
	b.mu.Unlock()
	b.cancelMu.Lock()
	b.cancels = nil
	b.cancelMu.Unlock()
	if conn != nil {
		return conn.Close()
	}
	return nil
}

func (b *Binding) call(ctx context.Context, operation string, request any) (Record, error) {
	log := logging.Default().Named("activity.client")
	if b == nil {
		log.Debugw(ctx, "activity report skipped", "operation", operation, "error_code", "unavailable")
		return Record{}, ErrUnavailable
	}
	b.mu.RLock()
	conn := b.conn
	b.mu.RUnlock()
	if conn == nil {
		log.Debugw(ctx, "activity report skipped", "operation", operation, "error_code", "unavailable")
		return Record{}, ErrUnavailable
	}
	request = withRun(request, b.sendsRuns())
	if err := ValidateRequest(operation, request); err != nil {
		log.Debugw(ctx, "activity report invalid", "operation", operation, "error_code", "invalid_request")
		return Record{}, err
	}
	payload, err := json.Marshal(withoutFormHints(request))
	if err != nil {
		log.Debugw(ctx, "activity report encode failed", "operation", operation, "error_type", fmt.Sprintf("%T", err))
		return Record{}, err
	}
	if len(payload) > maxRequestBytes {
		log.Debugw(ctx, "activity report too large", "operation", operation, "payload_bytes", len(payload))
		return Record{}, errors.New("activity payload exceeds limit")
	}
	response, err := pb.NewActivityReporterClient(conn).Report(ctx, &pb.ReportRequest{
		Version:   contract.ActivityWire,
		Operation: operation,
		Payload:   payload,
	})
	if err != nil {
		log.Debugw(ctx, "activity report failed", "operation", operation, "grpc_code", status.Code(err).String())
		return Record{}, err
	}
	var record Record
	if err := decodeLimit(response.Record, &record, maxResponseBytes); err != nil {
		log.Warnw(ctx, "activity response invalid", "operation", operation, "response_bytes", len(response.Record))
		return Record{}, err
	}
	return record, nil
}

// withoutFormHints is the request as it is sent: a presentation is the one place a report holds an action descriptor.
func withoutFormHints(request any) any {
	switch v := request.(type) {
	case Spec:
		v.Presentation = v.Presentation.WithoutFormHints()
		return v
	case BeginTaskRequest:
		v.Presentation = v.Presentation.WithoutFormHints()
		return v
	case ReportTaskRequest:
		v.Presentation = v.Presentation.WithoutFormHints()
		return v
	case FinishTaskRequest:
		if v.Presentation != nil {
			v.Presentation = new(v.Presentation.WithoutFormHints())
		}
		return v
	case AlertRequest:
		v.Presentation = v.Presentation.WithoutFormHints()
		return v
	}
	return request
}

// BeginTask begins a task. With Cancellation, the binding keeps OnCancel until
// FinishTask succeeds, for Cancel.
func (b *Binding) BeginTask(ctx context.Context, v BeginTaskRequest) (Record, error) {
	if (v.Cancellation == "") != (v.OnCancel == nil) {
		return Record{}, resourcev2.NewError("INVALID_REQUEST", "Invalid activity report.")
	}
	record, err := b.call(ctx, "begin-task", v)
	if err != nil || v.OnCancel == nil {
		return record, err
	}
	b.cancelMu.Lock()
	defer b.cancelMu.Unlock()
	if b.cancels == nil {
		b.cancels = make(map[string]func())
	}
	b.cancels[record.ID] = sync.OnceFunc(v.OnCancel)
	return record, nil
}

// Cancel runs the OnCancel of a task this process began, once, on its own goroutine,
// and reports whether the task is still running: false for a task this process did
// not begin with Cancellation, or that FinishTask already finished. It may race a
// FinishTask that is on its way: OnCancel can run while FinishTask is in flight, or
// just after it returned, so OnCancel must tolerate work that has already finished.
// A panic in OnCancel is recovered and logged.
func (b *Binding) Cancel(taskID string) bool {
	if b == nil {
		return false
	}
	b.cancelMu.Lock()
	onCancel, ok := b.cancels[taskID]
	b.cancelMu.Unlock()
	if ok {
		go runOnCancel(onCancel)
	}
	return ok
}

// runOnCancel runs a plugin's OnCancel on the goroutine Cancel started. A panic of
// the plugin's code ends the callback, not the plugin process.
func runOnCancel(onCancel func()) {
	defer func() {
		if recovered := recover(); recovered != nil {
			logging.Default().Named("activity.client").Errorw(context.Background(), "OnCancel panicked",
				"panic_type", fmt.Sprintf("%T", recovered),
				"stack", string(debug.Stack()),
			)
		}
	}()
	onCancel()
}

func (b *Binding) ReportTask(ctx context.Context, v ReportTaskRequest) (Record, error) {
	return b.call(ctx, "report-task", v)
}

func (b *Binding) FinishTask(ctx context.Context, v FinishTaskRequest) (Record, error) {
	record, err := b.call(ctx, "finish-task", v)
	if err == nil {
		b.cancelMu.Lock()
		delete(b.cancels, v.ID)
		b.cancelMu.Unlock()
	}
	return record, err
}

func (b *Binding) PublishMessage(ctx context.Context, v Spec) (Record, error) {
	return b.call(ctx, "publish-message", v)
}

func (b *Binding) UpsertAlert(ctx context.Context, v AlertRequest) (Record, error) {
	return b.call(ctx, "upsert-alert", v)
}

func (b *Binding) ResolveAlert(ctx context.Context, v ResolveAlertRequest) (Record, error) {
	return b.call(ctx, "resolve-alert", v)
}

type reporterServer struct {
	pb.UnimplementedActivityReporterServer
	reporter Reporter
}

func RegisterServer(reg grpc.ServiceRegistrar, reporter Reporter) {
	pb.RegisterActivityReporterServer(reg, &reporterServer{reporter: reporter})
}

func decode(data []byte, out any) error {
	return decodeLimit(data, out, maxRequestBytes)
}

func decodeLimit(data []byte, out any, limit int) error {
	if len(data) > limit {
		return errors.New("activity payload exceeds limit")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(out); err != nil {
		return err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("invalid trailing activity payload")
	}
	return nil
}

func (s *reporterServer) Report(ctx context.Context, req *pb.ReportRequest) (*pb.ReportResponse, error) {
	log := logging.Default().Named("activity.server")
	if req.GetVersion() != contract.ActivityWire {
		obs.Reject(ctx, log, "activity_report", "unsupported_version", "version", req.GetVersion())
		return nil, status.Error(codes.FailedPrecondition, "Unsupported activity version.")
	}
	var record Record
	var err error
	invoke := func(v any, call func() (Record, error)) {
		if err = decode(req.Payload, v); err != nil {
			return
		}
		_, keeps := s.reporter.(RunKeeper)
		receiveRun(v, keeps)
		if err = ValidateRequest(req.Operation, indirect(v)); err != nil {
			return
		}
		record, err = call()
	}
	switch req.Operation {
	case "begin-task":
		var v BeginTaskRequest
		invoke(&v, func() (Record, error) {
			return s.reporter.BeginTask(ctx, v)
		})
	case "publish-message":
		var v Spec
		invoke(&v, func() (Record, error) {
			return s.reporter.PublishMessage(ctx, v)
		})
	case "report-task":
		var v ReportTaskRequest
		invoke(&v, func() (Record, error) {
			return s.reporter.ReportTask(ctx, v)
		})
	case "finish-task":
		var v FinishTaskRequest
		invoke(&v, func() (Record, error) {
			return s.reporter.FinishTask(ctx, v)
		})
	case "upsert-alert":
		var v AlertRequest
		invoke(&v, func() (Record, error) {
			return s.reporter.UpsertAlert(ctx, v)
		})
	case "resolve-alert":
		var v ResolveAlertRequest
		invoke(&v, func() (Record, error) {
			return s.reporter.ResolveAlert(ctx, v)
		})
	default:
		obs.Reject(ctx, log, "activity_report", "unknown_operation")
		return nil, status.Error(codes.InvalidArgument, "Unknown activity operation.")
	}
	if err != nil {
		if _, ok := status.FromError(err); ok {
			log.Debugw(ctx, "activity report failed", "operation", req.Operation, "error_code", obs.ErrorCode(err, ""))
			return nil, err
		}
		// The reporter's error text is masked from the plugin; keep only its Go type locally.
		log.Debugw(ctx, "activity report rejected", "operation", req.Operation,
			"error_code", "invalid_request", "error_type", fmt.Sprintf("%T", err))
		return nil, status.Error(codes.InvalidArgument, "Activity report rejected.")
	}
	data, err := json.Marshal(toReply(record))
	if err != nil || len(data) > maxResponseBytes {
		log.Warnw(ctx, "activity response unavailable", "operation", req.Operation, "response_bytes", len(data))
		return nil, status.Error(codes.Internal, "Activity response unavailable.")
	}
	return &pb.ReportResponse{Record: data}, nil
}

// replyRecord is the record a plugin is told, as it is written: Record without the members SDK v0.34 does not know
// (FinishedAt, Action, Data and Task.CancelEffect), which a v0.34 decoder of the reply refuses. It is a type of its own
// so that the members of the reply are the ones this struct has, and the contract index says them.
type replyRecord struct {
	ID           string                          `json:"id"`
	Revision     uint64                          `json:"revision"`
	Source       Source                          `json:"source"`
	Kind         string                          `json:"kind"`
	Severity     string                          `json:"severity"`
	CreatedAt    string                          `json:"createdAt"`
	UpdatedAt    string                          `json:"updatedAt"`
	ObservedAt   string                          `json:"observedAt,omitempty"`
	ParentID     string                          `json:"parentId,omitempty"`
	Presentation resourcev2.ActivityPresentation `json:"presentation"`
	Task         *replyTask                      `json:"task,omitempty"`
	Alert        *Alert                          `json:"alert,omitempty"`
	Visibility   Visibility                      `json:"visibility"`
}

// replyTask is Task without CancelEffect.
type replyTask struct {
	State         string `json:"state"`
	Cancellation  string `json:"cancellation"`
	UnknownReason string `json:"unknownReason,omitempty"`
}

// toReply is the record a plugin is told. The reporter's own record is not changed.
func toReply(record Record) replyRecord {
	record.Presentation = record.Presentation.WithoutRun() // The SDK of a plugin can be older than the member.
	reply := replyRecord{
		ID: record.ID, Revision: record.Revision, Source: record.Source, Kind: record.Kind, Severity: record.Severity,
		CreatedAt: record.CreatedAt, UpdatedAt: record.UpdatedAt, ObservedAt: record.ObservedAt,
		ParentID: record.ParentID, Presentation: record.Presentation, Alert: record.Alert, Visibility: record.Visibility,
	}
	if record.Task != nil {
		reply.Task = &replyTask{
			State: record.Task.State, Cancellation: record.Task.Cancellation, UnknownReason: record.Task.UnknownReason,
		}
	}
	return reply
}

func indirect(v any) any {
	switch v := v.(type) {
	case *Spec:
		return *v
	case *BeginTaskRequest:
		return *v
	case *ReportTaskRequest:
		return *v
	case *FinishTaskRequest:
		return *v
	case *AlertRequest:
		return *v
	case *ResolveAlertRequest:
		return *v
	}
	return v
}

// ValidateRequest validates data shape; the host still checks ownership and transitions.
func ValidateRequest(operation string, request any) error {
	bad := func() error {
		return resourcev2.NewError("INVALID_REQUEST", "Invalid activity report.")
	}
	presentation := resourcev2.ValidateActivityPresentation
	// data checks a typed value and its encoded size against MaxRecordDataBytes.
	data := func(v *resourcev2.Value) error {
		if v == nil {
			return nil
		}
		if err := resourcev2.ValidateValue(*v); err != nil {
			return bad()
		}
		encoded, err := json.Marshal(v)
		if err != nil || len(encoded) > MaxRecordDataBytes {
			return bad()
		}
		return nil
	}
	spec := func(v Spec) error {
		if v.Severity != "" && v.Severity != "info" && v.Severity != "success" && v.Severity != "warning" && v.Severity != "error" {
			return bad()
		}
		return presentation(v.Presentation)
	}
	switch v := request.(type) {
	case Spec:
		if operation != "publish-message" {
			return bad()
		}
		return spec(v)
	case BeginTaskRequest:
		if operation != "begin-task" || (v.Cancellation != "" && v.Cancellation != "stop" && v.Cancellation != "detach") {
			return bad()
		}
		return spec(v.Spec)
	case ReportTaskRequest:
		if operation != "report-task" || v.ID == "" || (v.State != "" && v.State != "running" && v.State != "paused") {
			return bad()
		}
		if err := data(v.Data); err != nil {
			return err
		}
		return presentation(v.Presentation)
	case FinishTaskRequest:
		if operation != "finish-task" || v.ID == "" || (v.State != "succeeded" && v.State != "failed" && v.State != "cancelled" && v.State != "unknown") {
			return bad()
		}
		if err := data(v.Data); err != nil {
			return err
		}
		if v.Presentation != nil {
			return presentation(*v.Presentation)
		}
		return nil
	case AlertRequest:
		if operation != "upsert-alert" || v.Key == "" || v.ObservedAt == "" {
			return bad()
		}
		return spec(v.Spec)
	case ResolveAlertRequest:
		if operation != "resolve-alert" || v.Key == "" || v.ObservedAt == "" {
			return bad()
		}
		return nil
	default:
		return bad()
	}
}
