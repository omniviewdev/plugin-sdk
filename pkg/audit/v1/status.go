package audit

import (
	"context"
	"errors"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const errorDomain = "omniview.sdk.audit.v1"

var (
	ErrUnsupported            = classified(codes.Unimplemented, "UNSUPPORTED", "audit evidence operation is not supported")
	ErrIncompatible           = status.Error(codes.Unimplemented, "audit evidence contract is incompatible")
	ErrNotConfigured          = status.Error(codes.NotFound, "audit evidence profile is not configured")
	ErrForbidden              = status.Error(codes.PermissionDenied, "audit evidence scope is not authorized")
	ErrResetRequired          = status.Error(codes.FailedPrecondition, "audit evidence query must be restarted")
	ErrInvalidRequest         = status.Error(codes.InvalidArgument, "invalid audit evidence request")
	ErrResourceLimit          = status.Error(codes.ResourceExhausted, "audit evidence limit exceeded")
	ErrInvalidEvidence        = status.Error(codes.DataLoss, "invalid audit evidence reply")
	ErrUnavailable            = status.Error(codes.Unavailable, "audit evidence is unavailable")
	ErrAuthenticationRequired = status.Error(codes.Unauthenticated, "audit evidence authentication is required")
	ErrRateLimited            = classified(codes.ResourceExhausted, "RATE_LIMITED", "audit evidence source is rate limited")
)

func classified(code codes.Code, reason, text string) error {
	s, err := status.New(code, text).WithDetails(&errdetails.ErrorInfo{Domain: errorDomain, Reason: reason})
	if err != nil {
		panic(err) // A static generated status detail must marshal.
	}
	return s.Err()
}

// safeRPCError never propagates raw provider text or unreviewed status details.
func safeRPCError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, context.Canceled) {
		return status.Error(codes.Canceled, "audit evidence call canceled")
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return status.Error(codes.DeadlineExceeded, "audit evidence deadline exceeded")
	}
	switch code := status.Code(err); code {
	case codes.Unimplemented:
		if hasReason(err, "UNSUPPORTED") {
			return ErrUnsupported
		}
		return ErrIncompatible
	case codes.NotFound:
		return ErrNotConfigured
	case codes.PermissionDenied:
		return ErrForbidden
	case codes.FailedPrecondition:
		return ErrResetRequired
	case codes.InvalidArgument:
		return ErrInvalidRequest
	case codes.ResourceExhausted:
		if hasReason(err, "RATE_LIMITED") {
			return ErrRateLimited
		}
		return ErrResourceLimit
	case codes.DataLoss:
		return ErrInvalidEvidence
	case codes.Unauthenticated:
		return ErrAuthenticationRequired
	case codes.Canceled:
		return status.Error(code, "audit evidence call canceled")
	case codes.DeadlineExceeded:
		return status.Error(code, "audit evidence deadline exceeded")
	default:
		return ErrUnavailable
	}
}

func hasReason(err error, reason string) bool {
	for _, raw := range status.Convert(err).Details() {
		if info, ok := raw.(*errdetails.ErrorInfo); ok && info.Domain == errorDomain && info.Reason == reason {
			return true
		}
	}
	return false
}
