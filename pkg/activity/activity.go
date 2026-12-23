// Package activity reports process-owned tasks, observations, and messages to the host.
package activity

import (
	"context"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

type Source struct {
	PluginID     string                               `json:"pluginID,omitempty"`
	ConnectionID string                               `json:"connectionID,omitempty"`
	Resource     *resourcev2.ResourceNavigationIntent `json:"resource,omitempty"`
}

// Task is the state of a task record.
//
// CancelEffect is what Cancel does while Cancellation is not "unsupported": "stop"
// (it interrupts the work; what was done stays) or "detach" (it stops following;
// the work goes on). It is empty once Cancellation is "unsupported".
//
// UnknownReason is why an "unknown" task has no outcome: "observation-lost" is
// recorded for every task the host could no longer observe.
type Task struct {
	State         string `json:"state"`
	Cancellation  string `json:"cancellation"`
	CancelEffect  string `json:"cancelEffect,omitempty"`
	UnknownReason string `json:"unknownReason,omitempty"`
}

type Alert struct {
	Key            string `json:"key"`
	State          string `json:"state"`
	Occurrences    uint64 `json:"occurrences"`
	AcknowledgedAt string `json:"acknowledgedAt,omitempty"`
	SnoozedUntil   string `json:"snoozedUntil,omitempty"`
}

type Visibility struct {
	Collapsed      bool `json:"collapsed"`
	ToastDismissed bool `json:"toastDismissed"`
	Read           bool `json:"read"`
}

// MaxRecordDataBytes bounds the encoded JSON of a record's Data, and of the Data
// of a progress or finish report.
const MaxRecordDataBytes = 16384

// ActionPin names the action descriptor a resource action task ran.
type ActionPin struct {
	ID        string           `json:"id"`
	Label     string           `json:"label"`
	Streaming bool             `json:"streaming,omitempty"`
	Effect    sdkaction.Effect `json:"effect"`
	Scope     string           `json:"scope"`
	// Digest is the action.DescriptorDigest of the descriptor that ran.
	Digest string `json:"digest"`
}

// Record is one host-owned activity record.
//
// FinishedAt (RFC 3339) is set once, when a task reaches an outcome. Action pins
// the descriptor of a resource action task. Data is the latest typed data: a
// progress event's, then the result's. The reporter's reply to a plugin leaves out
// FinishedAt, Action, Data and Task.CancelEffect, which only the host's windows read.
type Record struct {
	ID           string                          `json:"id"`
	Revision     uint64                          `json:"revision"`
	Source       Source                          `json:"source"`
	Kind         string                          `json:"kind"`
	Severity     string                          `json:"severity"`
	CreatedAt    string                          `json:"createdAt"`
	UpdatedAt    string                          `json:"updatedAt"`
	ObservedAt   string                          `json:"observedAt,omitempty"`
	FinishedAt   string                          `json:"finishedAt,omitempty"`
	ParentID     string                          `json:"parentId,omitempty"`
	Presentation resourcev2.ActivityPresentation `json:"presentation"`
	Task         *Task                           `json:"task,omitempty"`
	Alert        *Alert                          `json:"alert,omitempty"`
	Action       *ActionPin                      `json:"action,omitempty"`
	Data         *resourcev2.Value               `json:"data,omitempty"`
	Visibility   Visibility                      `json:"visibility"`
}

type Snapshot struct {
	Revision uint64   `json:"revision"`
	Records  []Record `json:"records"`
}

// Change is one published batch: every record it changed, in its latest state and
// ascending by revision, and the ids it removed.
type Change struct {
	Revision   uint64   `json:"revision"`
	Records    []Record `json:"records,omitempty"`
	RemovedIDs []string `json:"removedIds,omitempty"`
}

type Subscription struct {
	ID       string   `json:"id"`
	Snapshot Snapshot `json:"snapshot"`
}

type Spec struct {
	Presentation resourcev2.ActivityPresentation `json:"presentation"`
	Source       *Source                         `json:"source,omitempty"`
	Severity     string                          `json:"severity,omitempty"`
	ParentID     string                          `json:"parentId,omitempty"`
}

// BeginTaskRequest begins a task.
type BeginTaskRequest struct {
	Spec
	// Cancellation is "stop" or "detach": what Cancel does. Empty: no Cancel is offered.
	Cancellation string `json:"cancellation,omitempty"`
	// OnCancel runs once when the person asks, on a goroutine of the SDK. It must
	// return quickly; the producer reports the outcome with FinishTask (state
	// "cancelled" when it stopped). It may run while a FinishTask of the same task is in
	// flight, or just after it returned. A panic in it is recovered and logged.
	// Required with Cancellation, and refused without it.
	OnCancel func() `json:"-"`
}

type ReportTaskRequest struct {
	ID           string                          `json:"id"`
	Presentation resourcev2.ActivityPresentation `json:"presentation"`
	State        string                          `json:"state,omitempty"`
	ObservedAt   string                          `json:"observedAt,omitempty"`
	Data         *resourcev2.Value               `json:"data,omitempty"`
}

type FinishTaskRequest struct {
	ID           string                           `json:"id"`
	State        string                           `json:"state"`
	Presentation *resourcev2.ActivityPresentation `json:"presentation,omitempty"`
	Data         *resourcev2.Value                `json:"data,omitempty"`
}

type AlertRequest struct {
	Spec
	Key        string `json:"key"`
	ObservedAt string `json:"observedAt"`
}

type ResolveAlertRequest struct {
	Key        string `json:"key"`
	ObservedAt string `json:"observedAt"`
}

type SetPresentationRequest struct {
	ID             string  `json:"id"`
	Collapsed      *bool   `json:"collapsed,omitempty"`
	ToastDismissed *bool   `json:"toastDismissed,omitempty"`
	Read           *bool   `json:"read,omitempty"`
	SnoozedUntil   *string `json:"snoozedUntil,omitempty"`
	Acknowledged   *bool   `json:"acknowledged,omitempty"`
}

type StartResourceActionRequest struct {
	PluginID     string                          `json:"pluginID"`
	Request      resourcev2.ActionRequest        `json:"request"`
	Presentation resourcev2.ActivityPresentation `json:"presentation"`
	ParentID     string                          `json:"parentId,omitempty"`
	// TargetID and Representation name the observed record of an instance action:
	// HostRecord.targetId and record.representation.id.
	TargetID       string `json:"targetId,omitempty"`
	Representation string `json:"representation,omitempty"`
	// DoneMessage is the sentence kept on success when the producer said none, at
	// most 4096 bytes.
	DoneMessage string `json:"doneMessage,omitempty"`
}

// Reporter reports observations only. The host supplies authenticated process provenance.
type Reporter interface {
	BeginTask(context.Context, BeginTaskRequest) (Record, error)
	ReportTask(context.Context, ReportTaskRequest) (Record, error)
	FinishTask(context.Context, FinishTaskRequest) (Record, error)
	PublishMessage(context.Context, Spec) (Record, error)
	UpsertAlert(context.Context, AlertRequest) (Record, error)
	ResolveAlert(context.Context, ResolveAlertRequest) (Record, error)
}
