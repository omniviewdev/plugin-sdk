package credentialtest

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"slices"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

// PromptReply authorizes one exact challenge, including its destination, form
// fields or loopback session. Set Disposition to Presented, Denied or Cancelled
// (the credential.Prompt* constants). Alternatively set Timeout alone to
// simulate a deadline without waiting. An unexpected challenge fails closed.
//
// Only the final, presented form or loopback challenge may have an Answer.
// The host never returns it from Prompt. If that attempt returns Pending, the
// host seals a copy for its next interactive Resume and clears it after use.
type PromptReply struct {
	redacted
	Challenge   credential.Prompt `json:"-"`
	Disposition credential.PromptDisposition
	Timeout     bool
	Answer      []byte `json:"-"`
}

var (
	errPromptScript = errors.New("credentialtest: prompt does not match the authorized script")
	errPromptDenied = errors.New("credentialtest: prompt denied")
)

// Access to this attempt, including its borrowed script, is serialized by
// providerState.mu. The operation is removed before any result is published.
type promptAttempt struct {
	redacted
	issuer      string
	interactive bool
	done        <-chan struct{}
	work        *providerWork
	inputs      []credential.Lease
	steps       []PromptReply
	next        int
	failure     error
	answer      []byte // Owned copy for this attempt only.
}

func (a *promptAttempt) close() {
	clear(a.answer)
	a.answer, a.steps, a.inputs, a.work = nil, nil, nil, nil
}

func (a *promptAttempt) refuse(err error) error {
	if a.failure == nil {
		a.failure = err
	}
	clear(a.answer)
	a.answer = nil
	return a.failure
}

func (a *promptAttempt) present(kind credential.PromptKind, matched bool) (credential.PromptDisposition, error) {
	if a.failure != nil || !a.interactive || !matched {
		return "", a.refuse(errPromptScript)
	}
	r := a.steps[a.next]
	a.next++
	if len(r.Answer) != 0 && (r.Timeout || r.Disposition != credential.PromptPresented || a.next != len(a.steps) ||
		kind != credential.KindFormMFA && kind != credential.KindOpenURL || len(r.Answer) > cw.MaxPromptAnswerBytes) {
		return "", a.refuse(errPromptScript)
	}
	if r.Timeout {
		if r.Disposition != "" {
			return "", a.refuse(errPromptScript)
		}
		return "", a.refuse(context.DeadlineExceeded)
	}
	switch r.Disposition {
	case credential.PromptPresented:
		a.answer = bytes.Clone(r.Answer)
	case credential.PromptDenied:
		a.failure = errPromptDenied
	case credential.PromptCancelled:
		a.failure = context.Canceled
	default:
		return "", a.refuse(errPromptScript)
	}
	// Denial and cancellation are real dispositions on the callback RPC. The
	// SDK also reports their failure class to the issuer. The host remembers
	// the refusal even if an issuer ignores that failure and returns a lease.
	return r.Disposition, nil
}

func (cb callbacks) Prompt(ctx context.Context, op string, p credential.Prompt) (credential.PromptDisposition, error) {
	s := &cb.h.provider
	cb.h.mu.Lock()
	s.mu.Lock()
	a := s.prompts[op]
	if a == nil || s.retired {
		s.mu.Unlock()
		cb.h.mu.Unlock()
		return "", errProviderReceipt
	}
	var want credential.Prompt
	if a.next < len(a.steps) {
		want = a.steps[a.next].Challenge
	}
	kind, matched := matchPrompt(p, want)
	call := Call{Method: MethodPrompt, Issuer: a.issuer, Prompt: kind}
	var d credential.PromptDisposition
	var err error
	select {
	case <-a.done:
		err = a.refuse(context.Canceled)
	default:
		if interrupted := ctx.Err(); interrupted != nil {
			err = a.refuse(credential.ProviderError(interrupted))
		} else if grant := cb.h.issuerGrantLocked(a.work, a.inputs, cb.h.Now()); grant != nil {
			err = a.refuse(grant)
		} else {
			d, err = a.present(kind, matched)
		}
	}
	s.mu.Unlock()
	cb.h.mu.Unlock()
	cb.h.record(call)
	return d, err
}

// The RPC delivers admitted value variants. Accept either values or non-nil
// pointers in the script, never an unknown type that merely embeds a prompt.
func matchPrompt(got, want credential.Prompt) (credential.PromptKind, bool) {
	switch v := got.(type) {
	case credential.DeviceCodePrompt:
		w, ok := want.(credential.DeviceCodePrompt)
		if p, ptr := want.(*credential.DeviceCodePrompt); ptr && p != nil {
			w, ok = *p, true
		}
		return credential.KindDeviceCode, ok && v == w
	case credential.OpenURLPrompt:
		w, ok := want.(credential.OpenURLPrompt)
		if p, ptr := want.(*credential.OpenURLPrompt); ptr && p != nil {
			w, ok = *p, true
		}
		return credential.KindOpenURL, ok && v == w
	case credential.FormPrompt:
		w, ok := want.(credential.FormPrompt)
		if p, ptr := want.(*credential.FormPrompt); ptr && p != nil {
			w, ok = *p, true
		}
		return credential.KindFormMFA, ok && slices.EqualFunc(v.Fields, w.Fields, sameField)
	case credential.ApprovalPendingPrompt:
		_, ok := want.(credential.ApprovalPendingPrompt)
		p, ptr := want.(*credential.ApprovalPendingPrompt)
		return credential.KindApprovalPending, ok || ptr && p != nil
	default:
		return "", false
	}
}

// sameField compares two form fields member by member. A form field carries no presentation, but a
// script may spell the absence of choices as an empty list, which crosses the wire as none.
func sameField(a, b credential.Field) bool {
	if !slices.Equal(a.Choices, b.Choices) {
		return false
	}
	a.Choices, b.Choices = nil, nil
	return reflect.DeepEqual(a, b)
}
