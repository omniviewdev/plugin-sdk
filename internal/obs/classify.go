package obs

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// KeyErrorType is the OTel semantic-convention key for an error's class.
const KeyErrorType = "error.type"

// KeyKindClass is the bounded resource kind class attribute.
const KeyKindClass = "omniview.resource.kind_class"

// Shared closed values of the error and kind classifications.
const (
	classCanceled         = "canceled"
	classDeadlineExceeded = "deadline_exceeded"
	classOther            = "other"
)

// ErrorType classifies err for logs and spans without its message text: a
// context cancellation or deadline, the gRPC status code name, or the Go type
// name of the innermost wrapped error. It returns "" for a nil error.
func ErrorType(err error) string {
	if err == nil {
		return ""
	}
	switch {
	case errors.Is(err, context.Canceled):
		return classCanceled
	case errors.Is(err, context.DeadlineExceeded):
		return classDeadlineExceeded
	}
	if s, ok := status.FromError(err); ok {
		switch s.Code() { //nolint:exhaustive // Every other code keeps its own name.
		case codes.Canceled:
			return classCanceled
		case codes.DeadlineExceeded:
			return classDeadlineExceeded
		default:
			return s.Code().String()
		}
	}
	// A type name never carries the message. Report the root cause of a single
	// wrap chain, because fmt.Errorf wrappers say nothing about the failure.
	for next := errors.Unwrap(err); next != nil; next = errors.Unwrap(err) {
		err = next
	}
	return fmt.Sprintf("%T", err)
}

// KindClass maps a resource type to a bounded class: core, apps, batch, k8s
// (other built-in Kubernetes groups), crd (a dotted API group) or other. The
// group is the type's first segment, split on "::" or "/". Raw kinds, which
// for custom resources name a third party's API group, never leave as a class.
func KindClass(resourceType string) string {
	group := resourceType
	if i := strings.Index(group, "::"); i >= 0 {
		group = group[:i]
	} else if j := strings.IndexByte(group, '/'); j >= 0 {
		group = group[:j]
	}
	group = strings.ToLower(group)
	switch group {
	case "core", "v1":
		return "core"
	case "apps":
		return "apps"
	case "batch":
		return "batch"
	case "autoscaling", "policy":
		return "k8s"
	}
	switch {
	case group == "k8s.io" || strings.HasSuffix(group, ".k8s.io"):
		return "k8s"
	case strings.Contains(group, "."):
		return "crd"
	default:
		return classOther
	}
}
