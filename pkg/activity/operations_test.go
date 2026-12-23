package activity

import (
	"context"
	"encoding/json"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/activity"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

// boundBinding returns a Binding whose reports reach reporter over a real gRPC pair.
func boundBinding(t *testing.T, reporter Reporter) *Binding {
	t.Helper()
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	RegisterServer(server, reporter)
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
	binding := &Binding{}
	if err := binding.Bind(conn); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { binding.Close() })
	return binding
}

// fixedReporter answers every report with one record.
type fixedReporter struct {
	Reporter
	record   Record
	begun    []BeginTaskRequest
	reported []ReportTaskRequest
	finished []FinishTaskRequest
}

func (r *fixedReporter) BeginTask(_ context.Context, v BeginTaskRequest) (Record, error) {
	r.begun = append(r.begun, v)
	return r.record, nil
}
func (r *fixedReporter) ReportTask(_ context.Context, v ReportTaskRequest) (Record, error) {
	r.reported = append(r.reported, v)
	return r.record, nil
}
func (r *fixedReporter) FinishTask(_ context.Context, v FinishTaskRequest) (Record, error) {
	r.finished = append(r.finished, v)
	return r.record, nil
}

func titled() Spec { return Spec{Presentation: resourcev2.ActivityPresentation{Title: "Restart"}} }

func TestCancelRunsOnCancelOnceAndAnswersFound(t *testing.T) {
	reporter := &fixedReporter{record: Record{ID: "task-1", Task: &Task{State: "running"}}}
	binding := boundBinding(t, reporter)
	var runs atomic.Int32
	if _, err := binding.BeginTask(context.Background(), BeginTaskRequest{
		Spec:         titled(),
		Cancellation: "detach",
		OnCancel:     func() { runs.Add(1) },
	}); err != nil {
		t.Fatal(err)
	}
	if reporter.begun[0].OnCancel != nil {
		t.Fatal("the callback crossed the wire")
	}
	if reporter.begun[0].Cancellation != "detach" {
		t.Fatalf("cancellation did not cross: %q", reporter.begun[0].Cancellation)
	}
	// Cancel starts a goroutine of its own: inside the bubble, Wait returns once every
	// one of them has returned, so a second run would show without any real delay.
	synctest.Test(t, func(t *testing.T) {
		for i := range 3 {
			if !binding.Cancel("task-1") {
				t.Fatalf("cancel %d of a live task answered not found", i)
			}
		}
		synctest.Wait()
		if got := runs.Load(); got != 1 {
			t.Fatalf("OnCancel ran %d times, want 1", got)
		}
		if binding.Cancel("never-begun") {
			t.Fatal("an unknown task was found")
		}
	})
}

// A panic in OnCancel is the plugin's: it ends the callback, and the plugin process and
// the binding stay up.
func TestCancelRecoversAPanicInOnCancel(t *testing.T) {
	reporter := &fixedReporter{record: Record{ID: "task-1", Task: &Task{State: "running"}}}
	binding := boundBinding(t, reporter)
	var runs atomic.Int32
	if _, err := binding.BeginTask(context.Background(), BeginTaskRequest{
		Spec: titled(), Cancellation: "stop", OnCancel: func() { runs.Add(1); panic("boom") },
	}); err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		if !binding.Cancel("task-1") {
			t.Fatal("a live task answered not found")
		}
		synctest.Wait()
		if runs.Load() != 1 {
			t.Fatalf("OnCancel ran %d times, want 1", runs.Load())
		}
		if !binding.Cancel("task-1") {
			t.Fatal("the task was lost after the panic")
		}
	})
}

func TestCancelIsFalseAfterFinishTask(t *testing.T) {
	reporter := &fixedReporter{record: Record{ID: "task-1", Task: &Task{State: "running"}}}
	binding := boundBinding(t, reporter)
	ran := make(chan struct{}, 1)
	if _, err := binding.BeginTask(context.Background(), BeginTaskRequest{
		Spec: titled(), Cancellation: "stop", OnCancel: func() { ran <- struct{}{} },
	}); err != nil {
		t.Fatal(err)
	}
	// A finish the host never saw leaves the task cancellable.
	if _, err := binding.FinishTask(context.Background(), FinishTaskRequest{ID: "task-1", State: "running"}); err == nil {
		t.Fatal("a non-terminal finish was admitted")
	}
	if !binding.Cancel("task-1") {
		t.Fatal("a refused finish dropped the cancel")
	}
	<-ran

	reporter2 := &fixedReporter{record: Record{ID: "task-2", Task: &Task{State: "running"}}}
	binding2 := boundBinding(t, reporter2)
	if _, err := binding2.BeginTask(context.Background(), BeginTaskRequest{
		Spec: titled(), Cancellation: "stop", OnCancel: func() { t.Error("OnCancel ran after FinishTask") },
	}); err != nil {
		t.Fatal(err)
	}
	reporter2.record = Record{ID: "task-2", Task: &Task{State: "succeeded"}}
	if _, err := binding2.FinishTask(context.Background(), FinishTaskRequest{ID: "task-2", State: "succeeded"}); err != nil {
		t.Fatal(err)
	}
	if binding2.Cancel("task-2") {
		t.Fatal("a finished task was found")
	}
	var nilBinding *Binding
	if nilBinding.Cancel("task-2") {
		t.Fatal("a nil binding found a task")
	}
}

func TestBeginTaskWithoutCancelCallbackIsNotCancellable(t *testing.T) {
	reporter := &fixedReporter{record: Record{ID: "task-1"}}
	binding := boundBinding(t, reporter)
	if _, err := binding.BeginTask(context.Background(), BeginTaskRequest{Spec: titled()}); err != nil {
		t.Fatal(err)
	}
	if binding.Cancel("task-1") {
		t.Fatal("a task begun without Cancellation was found")
	}
}

func TestBeginTaskRefusesCancellationWithoutCallbackAndCallbackWithoutCancellation(t *testing.T) {
	reporter := &fixedReporter{record: Record{ID: "task-1"}}
	binding := boundBinding(t, reporter)
	for name, request := range map[string]BeginTaskRequest{
		"cancellation without callback": {Spec: titled(), Cancellation: "stop"},
		"callback without cancellation": {Spec: titled(), OnCancel: func() {}},
		"unknown cancellation":          {Spec: titled(), Cancellation: "rollback", OnCancel: func() {}},
	} {
		if _, err := binding.BeginTask(context.Background(), request); err == nil {
			t.Fatalf("%s: admitted", name)
		}
	}
	if len(reporter.begun) != 0 {
		t.Fatal("a refused begin reached the host")
	}
}

func TestValidateRequestBeginTask(t *testing.T) {
	for _, cancellation := range []string{"", "stop", "detach"} {
		if err := ValidateRequest("begin-task", BeginTaskRequest{Spec: titled(), Cancellation: cancellation}); err != nil {
			t.Fatalf("cancellation %q refused: %v", cancellation, err)
		}
	}
	for _, cancellation := range []string{"rollback", "Stop", "unsupported", "requested"} {
		if err := ValidateRequest("begin-task", BeginTaskRequest{Spec: titled(), Cancellation: cancellation}); err == nil {
			t.Fatalf("cancellation %q admitted", cancellation)
		}
	}
	if err := ValidateRequest("begin-task", BeginTaskRequest{Spec: Spec{Severity: "loud", Presentation: titled().Presentation}}); err == nil {
		t.Fatal("a bad severity was admitted")
	}
	if err := ValidateRequest("begin-task", titled()); err == nil {
		t.Fatal("begin-task admitted a bare Spec")
	}
	if err := ValidateRequest("publish-message", BeginTaskRequest{Spec: titled()}); err == nil {
		t.Fatal("publish-message admitted a BeginTaskRequest")
	}
	if err := ValidateRequest("publish-message", titled()); err != nil {
		t.Fatalf("publish-message refused a Spec: %v", err)
	}
}

func TestValidateRequestRefusesOversizedAndInvalidData(t *testing.T) {
	small := resourcev2.Value{Kind: "string", String: "ok"}
	big := resourcev2.Value{Kind: "string", String: strings.Repeat("x", MaxRecordDataBytes)}
	if err := ValidateRequest("report-task", ReportTaskRequest{ID: "t", Presentation: titled().Presentation, Data: &small}); err != nil {
		t.Fatalf("small data refused: %v", err)
	}
	if err := ValidateRequest("finish-task", FinishTaskRequest{ID: "t", State: "succeeded", Data: &small}); err != nil {
		t.Fatalf("small data refused: %v", err)
	}
	if err := ValidateRequest("report-task", ReportTaskRequest{ID: "t", Presentation: titled().Presentation, Data: &big}); err == nil {
		t.Fatal("oversized progress data admitted")
	}
	if err := ValidateRequest("finish-task", FinishTaskRequest{ID: "t", State: "succeeded", Data: &big}); err == nil {
		t.Fatal("oversized result data admitted")
	}
	broken := resourcev2.Value{Kind: "string", String: "\xff"}
	if err := ValidateRequest("report-task", ReportTaskRequest{ID: "t", Presentation: titled().Presentation, Data: &broken}); err == nil {
		t.Fatal("an invalid value was admitted")
	}
	// The bound is on the encoded value: the 16384-byte limit holds for the JSON, not the Go string.
	edge := resourcev2.Value{Kind: "string", String: strings.Repeat("x", MaxRecordDataBytes-64)}
	encoded, err := json.Marshal(edge)
	if err != nil {
		t.Fatal(err)
	}
	want := len(encoded) <= MaxRecordDataBytes
	got := ValidateRequest("report-task", ReportTaskRequest{ID: "t", Presentation: titled().Presentation, Data: &edge}) == nil
	if got != want {
		t.Fatalf("encoded size %d: admitted=%v, want %v", len(encoded), got, want)
	}
}

func TestChangeCarriesRecords(t *testing.T) {
	data, err := json.Marshal(Change{Revision: 7, Records: []Record{{ID: "a", Revision: 6}, {ID: "b", Revision: 7}}, RemovedIDs: []string{"c"}})
	if err != nil {
		t.Fatal(err)
	}
	var members map[string]json.RawMessage
	if err := json.Unmarshal(data, &members); err != nil {
		t.Fatal(err)
	}
	if _, ok := members["records"]; !ok {
		t.Fatalf("change has no records member: %s", data)
	}
	if _, ok := members["record"]; ok {
		t.Fatalf("change still has a record member: %s", data)
	}
	var back Change
	if err := decodeLimit(data, &back, maxResponseBytes); err != nil {
		t.Fatal(err)
	}
	if len(back.Records) != 2 || back.Records[1].ID != "b" || back.RemovedIDs[0] != "c" {
		t.Fatalf("round trip lost records: %#v", back)
	}
	empty, _ := json.Marshal(Change{Revision: 1})
	if strings.Contains(string(empty), "record") {
		t.Fatalf("an empty change names records: %s", empty)
	}
}

// v034Task and v034Record are the record types of SDK v0.34, whose reporter replies are
// decoded with unknown members refused.
type v034Task struct {
	State         string `json:"state"`
	Cancellation  string `json:"cancellation"`
	UnknownReason string `json:"unknownReason,omitempty"`
}

type v034Record struct {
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
	Task         *v034Task                       `json:"task,omitempty"`
	Alert        *Alert                          `json:"alert,omitempty"`
	Visibility   Visibility                      `json:"visibility"`
}

func TestReporterReplyLeavesOutRecordMembersOfV035(t *testing.T) {
	data := resourcev2.Value{Kind: "string", String: "rolled out"}
	finished := Record{
		ID:           "task-1",
		Revision:     9,
		Source:       Source{PluginID: "authenticated-plugin"},
		Kind:         "task",
		Severity:     "success",
		CreatedAt:    "2026-12-09T10:00:00Z",
		UpdatedAt:    "2026-12-09T10:00:05Z",
		FinishedAt:   "2026-12-09T10:00:05Z",
		Presentation: resourcev2.ActivityPresentation{Title: "Restart"},
		Task:         &Task{State: "succeeded", Cancellation: "unsupported", CancelEffect: "detach"},
		Action:       &ActionPin{ID: "restart", Label: "Restart", Streaming: true, Effect: sdkaction.EffectWrite, Scope: "instance", Digest: strings.Repeat("a", 64)},
		Data:         &data,
	}
	reporter := &budgetReporter{record: finished}
	server := &reporterServer{reporter: reporter}
	for operation, request := range map[string]any{
		"begin-task":      BeginTaskRequest{Spec: titled()},
		"publish-message": titled(),
		"report-task":     ReportTaskRequest{ID: "task-1", Presentation: titled().Presentation},
		"finish-task":     FinishTaskRequest{ID: "task-1", State: "succeeded"},
		"upsert-alert":    AlertRequest{Spec: titled(), Key: "key", ObservedAt: "2026-12-09T10:00:00Z"},
		"resolve-alert":   ResolveAlertRequest{Key: "key", ObservedAt: "2026-12-09T10:00:00Z"},
	} {
		t.Run(operation, func(t *testing.T) {
			payload, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			response, err := server.Report(context.Background(),
				&pb.ReportRequest{Version: contract.ActivityWire, Operation: operation, Payload: payload})
			if err != nil {
				t.Fatal(err)
			}
			var old v034Record
			if err := decodeLimit(response.Record, &old, maxResponseBytes); err != nil {
				t.Fatalf("a v0.34 decoder refused the reply: %v", err)
			}
			if old.ID != "task-1" || old.Task == nil || old.Task.State != "succeeded" || old.Task.Cancellation != "unsupported" {
				t.Fatalf("the reply lost the members v0.34 reads: %#v", old)
			}
			var current Record
			if err := decodeLimit(response.Record, &current, maxResponseBytes); err != nil {
				t.Fatal(err)
			}
			if current.FinishedAt != "" || current.Action != nil || current.Data != nil || current.Task.CancelEffect != "" {
				t.Fatalf("the reply carries v0.35 members: %#v", current)
			}
		})
	}
	if reporter.record.FinishedAt == "" || reporter.record.Action == nil || reporter.record.Data == nil || reporter.record.Task.CancelEffect != "detach" {
		t.Fatalf("the reply edit changed the reporter's record: %#v", reporter.record)
	}
}

func TestRecordCarriesActionPinEffectInJSON(t *testing.T) {
	data := resourcev2.Value{Kind: "string", String: "v"}
	record := Record{
		ID:         "task-1",
		FinishedAt: "2026-12-09T10:00:05Z",
		Task:       &Task{State: "running", Cancellation: "available", CancelEffect: "stop"},
		Action:     &ActionPin{ID: "restart", Label: "Restart", Streaming: true, Effect: sdkaction.EffectWrite, Scope: "instance", Digest: "d"},
		Data:       &data,
	}
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(encoded), `"effect":"write"`) || strings.Contains(string(encoded), `"dangerous"`) {
		t.Fatalf("action pin did not carry its effect: %s", encoded)
	}
	var back Record
	if err := decodeLimit(encoded, &back, maxResponseBytes); err != nil {
		t.Fatal(err)
	}
	if back.FinishedAt != record.FinishedAt || back.Task.CancelEffect != "stop" || back.Action == nil || *back.Action != *record.Action || back.Data == nil || back.Data.String != "v" {
		t.Fatalf("round trip lost a member: %#v", back)
	}
	plain, err := json.Marshal(Record{ID: "task-2"})
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{"finishedAt", "action", "data", "cancelEffect"} {
		if strings.Contains(string(plain), member) {
			t.Fatalf("an empty %s was written: %s", member, plain)
		}
	}
}

func TestReportAndFinishCarryData(t *testing.T) {
	reporter := &fixedReporter{record: Record{ID: "task-1"}}
	binding := boundBinding(t, reporter)
	progress := resourcev2.Value{Kind: "string", String: "3/5"}
	result := resourcev2.Value{Kind: "string", String: "done"}
	if _, err := binding.ReportTask(context.Background(), ReportTaskRequest{ID: "task-1", Presentation: titled().Presentation, Data: &progress}); err != nil {
		t.Fatal(err)
	}
	if _, err := binding.FinishTask(context.Background(), FinishTaskRequest{ID: "task-1", State: "succeeded", Data: &result}); err != nil {
		t.Fatal(err)
	}
	if reporter.reported[0].Data == nil || reporter.reported[0].Data.String != "3/5" {
		t.Fatalf("progress data did not cross: %#v", reporter.reported[0])
	}
	if reporter.finished[0].Data == nil || reporter.finished[0].Data.String != "done" {
		t.Fatalf("result data did not cross: %#v", reporter.finished[0])
	}
}

func TestStartResourceActionRequestCarriesTargetAndDoneMessage(t *testing.T) {
	encoded, err := json.Marshal(StartResourceActionRequest{
		PluginID: "kubernetes",
		Request: resourcev2.ActionRequest{
			Route:      resourcev2.AccessRoute{Connection: "connection"},
			TypeTarget: &resourcev2.TypeActionTarget{Provider: "provider", Authority: "authority", Type: "type"},
			Action:     "restart", Input: resourcev2.Value{Kind: "null"},
		},
		TargetID: "t", Representation: "native", DoneMessage: "Restarted",
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{`"targetId":"t"`, `"representation":"native"`, `"doneMessage":"Restarted"`} {
		if !strings.Contains(string(encoded), member) {
			t.Fatalf("missing %s in %s", member, encoded)
		}
	}
	plain, err := json.Marshal(StartResourceActionRequest{PluginID: "kubernetes", Request: resourcev2.ActionRequest{
		Route:      resourcev2.AccessRoute{Connection: "connection"},
		TypeTarget: &resourcev2.TypeActionTarget{Provider: "provider", Authority: "authority", Type: "type"},
		Action:     "restart", Input: resourcev2.Value{Kind: "null"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{"targetId", "representation", "doneMessage"} {
		if strings.Contains(string(plain), member) {
			t.Fatalf("an empty %s was written: %s", member, plain)
		}
	}
}
