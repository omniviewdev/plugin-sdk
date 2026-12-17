package obs

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type typedError struct{}

func (typedError) Error() string { return "secret detail" }

func TestErrorTypeNeverCarriesText(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want string
	}{
		{nil, ""},
		{fmt.Errorf("secret: %w", context.Canceled), "canceled"},
		{fmt.Errorf("secret: %w", context.DeadlineExceeded), "deadline_exceeded"},
		{status.Error(codes.PermissionDenied, "secret"), "PermissionDenied"},
		{status.Error(codes.Canceled, "secret"), "canceled"},
		{status.Error(codes.DeadlineExceeded, "secret"), "deadline_exceeded"},
		{fmt.Errorf("outer secret: %w", fmt.Errorf("inner secret: %w", typedError{})), "obs.typedError"},
		{errors.New("secret"), "*errors.errorString"},
	} {
		if got := ErrorType(tc.err); got != tc.want {
			t.Errorf("ErrorType(%v) = %q, want %q", tc.err, got, tc.want)
		}
	}
}

func TestKindClass(t *testing.T) {
	for in, want := range map[string]string{
		"core::v1::Pod":                             "core",
		"apps::v1::Deployment":                      "apps",
		"batch/v1/Job":                              "batch",
		"networking.k8s.io::v1::Ingress":            "k8s",
		"policy::v1::PodDisruptionBudget":           "k8s",
		"cert-manager.io::v1::Certificate":          "crd",
		"internal.acme.example.com/v1alpha1/Widget": "crd",
		"opaque/type":                               "other",
		"":                                          "other",
	} {
		if got := KindClass(in); got != want {
			t.Errorf("KindClass(%q) = %q, want %q", in, got, want)
		}
	}
}
