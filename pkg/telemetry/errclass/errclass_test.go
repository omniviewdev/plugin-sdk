package errclass_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/errclass"
)

type codedError struct{ code string }

func (e codedError) Error() string     { return "coded " + e.code }
func (e codedError) ErrorCode() string { return e.code }

// TestClassifyTable covers every row of plan 03 §2.7.
func TestClassifyTable(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		outcome string
		typ     string
	}{
		{"nil", nil, errclass.OutcomeSuccess, ""},
		{"context canceled", context.Canceled, errclass.OutcomeCanceled, errclass.TypeCanceled},
		{"wrapped canceled", fmt.Errorf("list: %w", context.Canceled), errclass.OutcomeCanceled, errclass.TypeCanceled},
		{"grpc canceled", status.Error(codes.Canceled, "x"), errclass.OutcomeCanceled, errclass.TypeCanceled},
		{"deadline", context.DeadlineExceeded, errclass.OutcomeTimeout, errclass.TypeTimeout},
		{"grpc deadline", status.Error(codes.DeadlineExceeded, "x"), errclass.OutcomeTimeout, errclass.TypeTimeout},
		{"sdk TIMEOUT", codedError{"TIMEOUT"}, errclass.OutcomeTimeout, errclass.TypeTimeout},
		{"grpc not found", status.Error(codes.NotFound, "x"), errclass.OutcomeError, errclass.TypeNotFound},
		{"grpc unauthenticated", status.Error(codes.Unauthenticated, "x"), errclass.OutcomeError, errclass.TypeUnauthorized},
		{"grpc permission", status.Error(codes.PermissionDenied, "x"), errclass.OutcomeError, errclass.TypeForbidden},
		{"grpc exists", status.Error(codes.AlreadyExists, "x"), errclass.OutcomeError, errclass.TypeConflict},
		{"grpc aborted", status.Error(codes.Aborted, "x"), errclass.OutcomeError, errclass.TypeConflict},
		{"grpc invalid", status.Error(codes.InvalidArgument, "x"), errclass.OutcomeError, errclass.TypeInvalid},
		{"grpc precondition", status.Error(codes.FailedPrecondition, "x"), errclass.OutcomeError, errclass.TypeInvalid},
		{"grpc unavailable", status.Error(codes.Unavailable, "x"), errclass.OutcomeError, errclass.TypeUnavailable},
		{"grpc exhausted", status.Error(codes.ResourceExhausted, "x"), errclass.OutcomeError, errclass.TypeUnavailable},
		{"grpc internal", status.Error(codes.Internal, "x"), errclass.OutcomeError, errclass.TypeInternal},
		{"grpc unknown", status.Error(codes.Unknown, "x"), errclass.OutcomeError, errclass.TypeInternal},
		{"wrapped grpc", fmt.Errorf("call: %w", status.Error(codes.NotFound, "x")),
			errclass.OutcomeError, errclass.TypeNotFound},
		{"sdk code", fmt.Errorf("get: %w", codedError{"PERMISSION_DENIED"}), errclass.OutcomeError, errclass.TypeForbidden},
		{"resource error", fmt.Errorf("list: %w", &resourcev2.ResourceOperationError{Code: "UNAUTHORIZED"}),
			errclass.OutcomeError, errclass.TypeUnauthorized},
		{"unknown sdk code", codedError{"SOMETHING_NEW"}, errclass.OutcomeError, errclass.TypeUnknown},
		{"anything else", errors.New("boom"), errclass.OutcomeError, errclass.TypeUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := errclass.Classify(tc.err)
			if got.Outcome != tc.outcome || got.ErrorType != tc.typ {
				t.Fatalf("Classify = %+v, want {%s %s}", got, tc.outcome, tc.typ)
			}
		})
	}
}

func TestFromCodeCoversTheSDKVocabulary(t *testing.T) {
	// Every code resourcev2.IsErrorCode accepts maps to a class, except
	// PARTIAL_RESULT, which is not a failure kind on its own.
	for _, code := range []string{
		"NOT_FOUND", "ALREADY_EXISTS", "PERMISSION_DENIED", "INVALID_INPUT",
		"CONFLICT", "INTERNAL", "UNAVAILABLE", "TIMEOUT", "FILTER_UNKNOWN_FIELD",
		"FILTER_INVALID_OPERATOR", "FORBIDDEN", "UNAUTHORIZED", "CONNECTION_ERROR",
		"CERTIFICATE_ERROR", "INVALID_REQUEST", "UNSUPPORTED", "CANCELLED",
		"RESOURCE_LIMIT", "CONTINUATION_EXPIRED", "RESET_REQUIRED",
		"PROVIDER_ERROR", "GRANT_DENIED", "CONNECTION_NOT_STARTED", "OWNER_UNAVAILABLE", "DELEGATION_NOT_ACTIVE",
	} {
		c, ok := errclass.FromCode(code)
		if !ok || c.ErrorType == "" || c.ErrorType == errclass.TypeUnknown {
			t.Errorf("FromCode(%q) = %+v, %v", code, c, ok)
		}
	}
	if _, ok := errclass.FromCode("PARTIAL_RESULT"); ok {
		t.Error("PARTIAL_RESULT should not classify")
	}
}

var errStatusReason = errors.New("status reason Timeout")

func TestRegisteredMapperRunsBeforeCodesAndCanBeRemoved(t *testing.T) {
	remove := errclass.Register(func(err error) (errclass.Class, bool) {
		if errors.Is(err, errStatusReason) {
			return errclass.Class{ErrorType: errclass.TypeTimeout}, true
		}
		return errclass.Class{}, false
	})
	err := fmt.Errorf("k8s: %w", errStatusReason)
	if got := errclass.Classify(err); got != errclass.OfType(errclass.TypeTimeout) {
		t.Fatalf("with mapper: %+v", got)
	}
	// A mapper's out-of-vocabulary type is normalized.
	removeOdd := errclass.Register(func(err error) (errclass.Class, bool) {
		return errclass.Class{ErrorType: "Gone"}, errors.Is(err, fs.ErrNotExist)
	})
	if got := errclass.Classify(fs.ErrNotExist); got != errclass.OfType(errclass.TypeUnknown) {
		t.Fatalf("odd mapper: %+v", got)
	}
	removeOdd()
	remove()
	if got := errclass.Classify(err); got.ErrorType != errclass.TypeUnknown {
		t.Fatalf("after remove: %+v", got)
	}
	errclass.Register(nil)() // a nil mapper is ignored
}

func TestRegisterIsSafeAlongsideClassify(_ *testing.T) {
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			remove := errclass.Register(func(error) (errclass.Class, bool) { return errclass.Class{}, false })
			remove()
		}()
		go func() {
			defer wg.Done()
			_ = errclass.Classify(errors.New("x"))
		}()
	}
	wg.Wait()
}

func TestGoTypeIsTheInnermostError(t *testing.T) {
	inner := &fs.PathError{Op: "open", Path: "/secret", Err: fs.ErrNotExist}
	kv := errclass.GoType(fmt.Errorf("load: %w", inner))
	if string(kv.Key) != errclass.KeyGoType {
		t.Fatalf("key %q", kv.Key)
	}
	// PathError wraps fs.ErrNotExist, an *errors.errorString.
	if got := kv.Value.AsString(); got != "*errors.errorString" {
		t.Fatalf("go type %q", got)
	}
	joined := errors.Join(codedError{"X"}, errors.New("y"))
	if got := errclass.GoType(joined).Value.AsString(); got != "errclass_test.codedError" {
		t.Fatalf("joined go type %q", got)
	}
	if empty := errclass.GoType(nil); empty.Key != "" {
		t.Fatalf("nil: %v", empty)
	}
}

func TestClassAttributesAndFailed(t *testing.T) {
	if a := errclass.Success().Attributes(); len(a) != 1 || a[0].Value.AsString() != errclass.OutcomeSuccess {
		t.Fatalf("success attrs %v", a)
	}
	c := errclass.OfType(errclass.TypeNotFound)
	if a := c.Attributes(); len(a) != 2 || a[1].Value.AsString() != errclass.TypeNotFound {
		t.Fatalf("error attrs %v", a)
	}
	if !c.Failed() || !errclass.OfType(errclass.TypeTimeout).Failed() || errclass.OfType(errclass.TypeCanceled).Failed() {
		t.Fatal("Failed")
	}
	if errclass.FromGRPC(codes.OK) != errclass.Success() {
		t.Fatal("grpc OK")
	}
}
