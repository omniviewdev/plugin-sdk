package signalstest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// The places that the kit finds a violation.
const (
	inProcess = "in-process"
	overWire  = "wire"
)

// report collects the violations of a run, each once. It is safe for use by the goroutines of a provider, which the
// stream checks watch.
type report struct {
	mu   sync.Mutex
	seen map[Violation]struct{}
	list []Violation
}

// at returns the reporter of one place.
func (r *report) at(over string) *reporter { return &reporter{report: r, over: over} }

type reporter struct {
	*report
	over string
}

//nolint:goprintffuncname // A report reads as add(rule, sentence, ...), and the rule is its first argument.
func (r *reporter) add(rule Rule, format string, args ...any) {
	v := Violation{Rule: rule, Over: r.over, Detail: fmt.Sprintf(format, args...)}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, again := r.seen[v]; again {
		return
	}
	if r.seen == nil {
		r.seen = map[Violation]struct{}{}
	}
	r.seen[v] = struct{}{}
	r.list = append(r.list, v)
}

// refused reports a refusal of the SDK under the rule of the kit that it belongs to, or under fallback. The SDK's
// refusal is in its own words, which hold no byte that a provider sent.
func (r *reporter) refused(what string, err error, fallback Rule) {
	rule, detail := classify(err, fallback)
	r.add(rule, "%s breaks a rule of the SDK: %s", what, detail)
}

// classify returns the rule of the kit that a refusal of the SDK is, and the refusal as a sentence.
func classify(err error, fallback Rule) (Rule, string) {
	var refusal *signals.Error
	if !errors.As(err, &refusal) {
		return fallback, "the SDK refused it"
	}
	switch {
	case refusal.Rule == signals.RuleLogBody:
		return RuleBody, refusal.Error()
	case isText(refusal):
		return RuleText, refusal.Error()
	case refusal.Rule == signals.RuleTimeOrder || refusal.Rule == signals.RuleEventOrder:
		return RuleSort, refusal.Error()
	case refusal.Rule == signals.RuleSize || refusal.Rule == signals.RuleTableSize:
		return RuleBudget, refusal.Error()
	}
	return fallback, refusal.Error()
}

// isText reports whether a refusal is of the text rule: a text that has a control or a format character, or that is not
// UTF-8. The sentences are the SDK's (pkg/signals/text.go and validate.go), and name what the text is.
func isText(e *signals.Error) bool {
	return strings.Contains(e.Detail, "has a control or format character") ||
		strings.Contains(e.Detail, "is not valid UTF-8")
}

// kindOf names, for a failure of a call, the kind of the error that the host would read: the code of the status that a
// call through the glue returned, or the kind that the provider's error has. It never holds the text of the error.
func kindOf(err error) string {
	// A typed error is read before a status that it wraps, as the glue reads it.
	var typed *signals.ProviderError
	if s, ok := status.FromError(err); ok && s.Code() != codes.Unknown && !errors.As(err, &typed) {
		return s.Code().String()
	}
	switch signals.ProviderErrorKindOf(err) {
	case signals.FailUnsupported:
		return codes.Unimplemented.String()
	case signals.FailNotFound:
		return codes.NotFound.String()
	case signals.FailInvalid:
		return codes.InvalidArgument.String()
	case signals.FailUnavailable:
		return codes.Unavailable.String()
	case signals.FailDeadline:
		return codes.DeadlineExceeded.String()
	case signals.FailTooLarge:
		return codes.ResourceExhausted.String()
	case signals.FailCanceled:
		return codes.Canceled.String()
	case signals.FailDenied:
		return codes.PermissionDenied.String()
	case signals.FailInternal:
		return codes.Internal.String()
	}
	if errors.Is(err, context.Canceled) {
		return codes.Canceled.String()
	}
	return codes.Internal.String()
}

// causeWord says the cause that a session ended with, which the SDK has held to the causes there are.
func causeWord(c signals.EndCause) string {
	if !slices.Contains(signals.EndCauses(), c) {
		return "no cause"
	}
	return string(c)
}
