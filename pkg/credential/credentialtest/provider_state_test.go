package credentialtest //nolint:testpackage // Only the host can inspect its owned buffers after a real handoff.

import (
	"bytes"
	"context"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
)

// The host which offers the revocation handle keeps two buffers for a live lease, the issuer's private state and
// the handle, and clears both.
func TestProviderClearsOwnedContinuationAndLeaseState(t *testing.T) {
	ticket, answer := []byte("private-ticket"), []byte("private-answer")
	first, second := []byte("first-private-state"), []byte("second-private-state")
	firstHandle, secondHandle := []byte("first-revocation-handle"), []byte("second-revocation-handle")
	form := credential.FormPrompt{Fields: []credential.Field{{Name: "otp", Required: true, Secret: true}}}
	issuer := ownedStateIssuer(form, ticket, answer, [2][]byte{first, second}, [2][]byte{firstHandle, secondHandle})
	h := Mount(t, "signer", credential.PluginOpts{Issuers: []credential.Issuer{issuer}},
		WithFeatures(protocol.FeatureRevocationHandle))
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := h.Discover(ctx, "issue"); err != nil {
		t.Fatal("issuer did not discover its candidate")
	}
	begin := func() (IssuerResult, []byte, []byte) {
		t.Helper()
		r, err := h.Issue(ctx, "issue", "sign", Attempt{Interactive: true,
			Prompts: []PromptReply{{Challenge: form, Disposition: credential.PromptPresented, Answer: answer}}})
		if err != nil {
			t.Fatal("issuer did not return pending work")
		}
		h.provider.mu.Lock()
		defer h.provider.mu.Unlock()
		w := h.provider.receipts[r]
		if w == nil || !bytes.Equal(w.ticket, ticket) || !bytes.Equal(w.answer, answer) {
			t.Fatal("host did not seal the continuation")
		}
		return r, w.ticket, w.answer
	}
	state := func(r IssuerResult) ([]byte, []byte, []byte) {
		t.Helper()
		h.provider.mu.Lock()
		defer h.provider.mu.Unlock()
		w := h.provider.receipts[r]
		if w == nil || len(w.handle) == 0 || len(w.private) == 0 || len(w.revocation) == 0 {
			t.Fatal("host did not retain the addressed lease state")
		}
		return w.handle, w.private, w.revocation
	}
	cleared := func(buf []byte) bool { return len(buf) != 0 && bytes.Count(buf, []byte{0}) == len(buf) }
	p, hostTicket, hostAnswer := begin()
	active, err := h.Resume(ctx, p, Attempt{Interactive: true})
	if err != nil || !cleared(hostTicket) || !cleared(hostAnswer) {
		t.Fatal("resume did not consume and clear its continuation")
	}
	handle, previous, previousRevocation := state(active)
	next, err := h.Renew(ctx, active, Attempt{})
	if err != nil || !cleared(previous) || !cleared(previousRevocation) || cleared(handle) {
		t.Fatal("renewal did not replace only the old private state and revocation handle")
	}
	_, current, currentRevocation := state(next)
	if _, err = h.Revoke(ctx, next); err != nil || !cleared(current) || !cleared(currentRevocation) || !cleared(handle) {
		t.Fatal("terminal revocation retained host-owned lease bytes")
	}
	_, hostTicket, hostAnswer = begin()
	h.Advance(time.Hour)
	if !cleared(hostTicket) || !cleared(hostAnswer) {
		t.Fatal("fake clock expiry retained idle pending work")
	}
	_, hostTicket, hostAnswer = begin()
	h.Retire()
	if !cleared(hostTicket) || !cleared(hostAnswer) ||
		string(ticket) != "private-ticket" || string(answer) != "private-answer" ||
		string(first) != "first-private-state" || string(second) != "second-private-state" ||
		string(firstHandle) != "first-revocation-handle" || string(secondHandle) != "second-revocation-handle" {
		t.Fatal("retirement failed to clear only host-owned protected state")
	}
}

func ownedStateIssuer(form credential.Prompt, ticket, answer []byte, states, handles [2][]byte) credential.Issuer {
	issue := func(n int) credential.IssuedLease {
		l := credential.Issued(credential.Bearer([]byte("fixture")), credential.Static())
		l.IssuerPrivateState, l.RevocationHandle, l.Renewable = states[n], handles[n], true
		return l
	}
	meta := credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Signer"}
	return credential.Issuer{ID: "issue", Produces: credential.TypeBearer, Revocation: credential.Explicit,
		Interaction: []credential.PromptKind{credential.KindFormMFA},
		Discover:    credential.OneCandidate("sign", meta),
		Issue: func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			if len(r.PendingHandle) != 0 {
				if !bytes.Equal(r.PendingHandle, ticket) || !bytes.Equal(r.ProtectedPromptAnswer, answer) {
					return nil, credential.ErrInvalidMaterial
				}
				return issue(0), nil
			}
			if _, err := r.Prompt(ctx, form); err != nil {
				return nil, err
			}
			return credential.Pending{Handle: ticket, RetryAfter: time.Second}, nil
		},
		Renew: func(context.Context, credential.LeaseOperation) (credential.IssueResult, error) {
			return issue(1), nil
		},
		Revoke: func(context.Context, credential.LeaseOperation) (credential.Observation, error) {
			return credential.Observation{Outcome: credential.ObservationRevoked, ObservedAt: time.Unix(1, 0)}, nil
		},
	}
}
