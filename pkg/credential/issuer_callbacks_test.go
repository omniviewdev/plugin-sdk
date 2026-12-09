package credential //nolint:testpackage // Exercise operation lifetimes across both authenticated transports.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
)

// Only the issuer role is offered: issuer inputs are not consumer slots.
func bindIssuerCallbacks(t *testing.T, clock timeutil.Clock, opts PluginOpts, host HostService,
	prompts bool,
) *brokerFixture {
	t.Helper()
	f := newBrokerFixture(t, clock, opts)
	roles := []protocol.Feature{protocol.FeatureMaterial, protocol.FeatureIssuers, protocol.FeatureHostCallback}
	if prompts {
		roles = append(roles, protocol.FeaturePrompt)
	}
	agreed, err := f.client.Negotiate(t.Context(), roles)
	require.NoError(t, err)
	require.ElementsMatch(t, roles, agreed)
	_, err = f.client.Declarations(t.Context(), fixtureOwner)
	require.NoError(t, err)
	stop, err := f.client.ServeCredentials(t.Context(), host)
	require.NoError(t, err)
	t.Cleanup(stop)
	return f
}

func issuerParentLease(revision uint64) Lease {
	return Lease{Type: TypeBearer, Issuer: IssuerRef{Plugin: fixtureOwner, Issuer: "upstream"},
		Handle: []byte("upstream-lease"), Revision: revision, Expiry: Static(), Revocation: TTLBound,
		Material: Bearer([]byte(canary))}
}

type issuerActions struct {
	input  func(context.Context, string) (Lease, error)
	prompt func(context.Context, Prompt) (PromptDisposition, error)
}

type issuerVisit struct {
	ctx context.Context
	issuerActions
	unknown, missing error
}

type interactiveAttempt struct {
	form           FormPrompt
	ticket, answer []byte
	visits         chan issuerVisit
}

func (s interactiveAttempt) run(ctx context.Context, id string, hidden bool, pending, submitted []byte,
	a issuerActions,
) (IssueResult, error) {
	// Deliberately do not pass the incoming RPC context to callbacks. It is
	// the operation, not the author's chosen context, that bounds authority.
	call := ambientContext(context.Background())
	_, unknown := a.input(call, "registry") // A consumer slot, not an issuer input.
	_, missing := a.input(call, "absent")
	select {
	case s.visits <- issuerVisit{ctx: ctx, issuerActions: a, unknown: unknown, missing: missing}:
	default:
		return nil, classError(codes.Internal)
	}
	if !hidden {
		return nil, classError(codes.Internal)
	}
	if id == "silent" || id == "denied" || id == "cancelled" {
		_, err := a.prompt(call, s.form)
		return nil, err
	}
	if id == "missing" {
		return nil, missing
	}
	for _, bad := range []Prompt{ApprovalPendingPrompt{}, (*FormPrompt)(nil)} {
		if _, err := a.prompt(call, bad); status.Code(err) != codes.InvalidArgument {
			return nil, classError(codes.Internal)
		}
	}
	lease, err := a.input(call, "cloud")
	if err != nil {
		return nil, err
	}
	defer lease.Wipe()
	if !bytes.Equal(lease.Material["token"], []byte(canary)) {
		return nil, ErrInvalidMaterial
	}
	if len(pending) != 0 {
		if !bytes.Equal(pending, s.ticket) || !bytes.Equal(submitted, s.answer) {
			return nil, classError(codes.PermissionDenied)
		}
		return Issued(Bearer([]byte("derived")), Static()), nil
	}
	disposition, err := a.prompt(call, s.form)
	if err != nil {
		return nil, err
	}
	if disposition != PromptPresented {
		return nil, classError(codes.Internal)
	}
	return Pending{Handle: bytes.Clone(s.ticket), RetryAfter: time.Minute}, nil
}

type issuerGetSeen struct {
	ctx context.Context
	ref [sha256.Size]byte
}

type issuerPromptSeen struct {
	ctx context.Context
	id  string
}

func (s interactiveAttempt) host(gets chan<- issuerGetSeen, prompts chan<- issuerPromptSeen) *callbackTestHost {
	return &callbackTestHost{
		get: func(ctx context.Context, ref []byte) (Lease, error) {
			select {
			case gets <- issuerGetSeen{ctx: ctx, ref: sha256.Sum256(ref)}:
			default:
				return Lease{}, classError(codes.Internal)
			}
			return issuerParentLease(2), nil
		},
		prompt: func(ctx context.Context, id string, p Prompt) (PromptDisposition, error) {
			select {
			case prompts <- issuerPromptSeen{ctx: ctx, id: id}:
			default:
				return "", classError(codes.Internal)
			}
			f, ok := p.(FormPrompt)
			if !ok || len(f.Fields) != 1 || !reflect.DeepEqual(f.Fields[0], s.form.Fields[0]) {
				return "", classError(codes.InvalidArgument)
			}
			switch id {
			case "cancelled":
				return PromptCancelled, nil
			case "denied":
				return PromptDenied, nil
			default:
				return PromptPresented, nil
			}
		},
	}
}

// Receipt validation is after the raw primary RPC. A host must not keep an
// operation's callback authority alive while validating that result.
type issuerReceiptClock struct {
	timeutil.Clock
	received func(time.Time)
}

func (c issuerReceiptClock) Now() time.Time {
	at := c.Clock.Now()
	c.received(at)
	return at
}

func TestIssuerReentersHostAndResumesWithoutRetainingAuthority(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	issuer := &opts.Issuers[0]
	issuer.Requires = []Slot{
		{Name: "cloud", Accepts: []string{TypeBearer}}, {Name: "absent", Accepts: []string{TypeBasic}},
	}
	issuer.Interaction = []PromptKind{KindFormMFA}
	visits := make(chan issuerVisit, 1)
	form := FormPrompt{Fields: []Field{{Name: "otp", Required: true, Secret: true}}}
	ticket, answer := []byte("pending-"+canary), []byte("answer-"+canary)
	s := interactiveAttempt{form: form, ticket: ticket, answer: answer, visits: visits}
	forged := []SourceRef{{Slot: "absent", Ref: []byte("substitute")}}
	issuer.Issue = func(ctx context.Context, r IssueRequest) (IssueResult, error) {
		id, hidden := r.OperationID, len(r.Inputs) == 0
		r.OperationID, r.Silent, r.Inputs = "another-operation", !r.Silent, forged
		return s.run(ctx, id, hidden, r.PendingHandle, r.ProtectedPromptAnswer, issuerActions{r.Input, r.Prompt})
	}
	issuer.Renew = func(ctx context.Context, r LeaseOperation) (IssueResult, error) {
		id, hidden := r.OperationID, len(r.Inputs) == 0
		r.OperationID, r.Silent, r.Inputs = "another-operation", !r.Silent, forged
		return s.run(ctx, id, hidden, r.PendingHandle, r.ProtectedPromptAnswer, issuerActions{r.Input, r.Prompt})
	}
	gets, prompts := make(chan issuerGetSeen, 1), make(chan issuerPromptSeen, 1)
	p := bindIssuerCallbacks(t, clock, opts, s.host(gets, prompts), true).client
	call := func(id string, renew, silent bool, ref, pending, submitted []byte) (IssueResult, error) {
		p.clock = issuerReceiptClock{clock, func(time.Time) {
			require.Nil(t, p.scopes.lookup(ref, false), "input must retire before receipt validation")
			require.Nil(t, p.scopes.forPrompt(id, KindFormMFA), "prompt must retire before receipt validation")
		}}
		inputs := []SourceRef{{Slot: "cloud", Ref: ref}}
		ctx, cancel := context.WithDeadline(ambientContext(t.Context()), time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC))
		defer cancel()
		if renew {
			op := testOperation()
			op.OperationID, op.Inputs, op.Silent, op.MaxTTL = id, inputs, silent, 0
			op.PendingHandle, op.ProtectedPromptAnswer = pending, submitted
			return p.Renew(ctx, op)
		}
		r := testIssue()
		r.OperationID, r.Inputs, r.Silent, r.MaxTTL = id, inputs, silent, 0
		r.PendingHandle, r.ProtectedPromptAnswer = pending, submitted
		return p.Issue(ctx, r)
	}
	checkVisit := func(id string, ref []byte, gotInput, prompted bool) {
		t.Helper()
		require.Len(t, visits, 1)
		v := awaitValue(t, visits, "issuer visit")
		requireCleanAuthorContext(v.ctx, t)
		require.ErrorIs(t, v.unknown, ErrUnknownSlot)
		var missing *FailureError
		require.ErrorAs(t, v.missing, &missing)
		require.Equal(t, "absent", missing.Slot)
		require.ErrorIs(t, missing, ErrCredentialRequired)
		if gotInput {
			require.Len(t, gets, 1)
			seen := awaitValue(t, gets, "issuer input callback")
			require.Equal(t, sha256.Sum256(ref), seen.ref, "substituted input reached host")
			requireCleanAuthorContext(seen.ctx, t)
			_, bounded := seen.ctx.Deadline()
			require.True(t, bounded, "Input must transmit the operation deadline to the host")
		}
		if prompted {
			require.Len(t, prompts, 1)
			seen := awaitValue(t, prompts, "issuer prompt callback")
			require.Equal(t, id, seen.id, "mutable request redirected the prompt")
			requireCleanAuthorContext(seen.ctx, t)
			_, bounded := seen.ctx.Deadline()
			require.True(t, bounded, "Prompt must transmit the operation deadline to the host")
		}
		_, err := v.input(t.Context(), "cloud")
		require.ErrorIs(t, err, context.Canceled)
		_, err = v.prompt(t.Context(), form)
		require.ErrorIs(t, err, context.Canceled)
		require.Empty(t, gets)
		require.Empty(t, prompts)
		require.Nil(t, p.scopes.forSource(ref))
		require.Nil(t, p.scopes.forPrompt(id, KindFormMFA))
	}
	for _, renew := range []bool{false, true} {
		id := "issue"
		if renew {
			id = "renew"
		}
		first := []byte(id + "-first")
		out, err := call(id, renew, false, first, nil, nil)
		require.NoError(t, err)
		pending, ok := out.(Pending)
		require.True(t, ok)
		require.True(t, bytes.Equal(pending.Handle, ticket))
		require.Equal(t, time.Minute, pending.RetryAfter)
		checkVisit(id, first, true, true)

		clock.Advance(pending.RetryAfter) // No blocked RPC or sleep for a person.
		second := []byte(id + "-resume")
		resumeID := id + "-next-attempt"
		out, err = call(resumeID, renew, false, second, pending.Handle, answer)
		require.NoError(t, err)
		lease, ok := out.(IssuedLease)
		require.True(t, ok)
		require.True(t, bytes.Equal(lease.Material["token"], []byte("derived")))
		checkVisit(resumeID, second, true, false)
	}
	for _, tc := range []struct {
		id       string
		code     codes.Code
		kind     RequirementError
		prompted bool
	}{
		{"silent", codes.Unauthenticated, ErrInteractionRequired, false},
		{"missing", codes.Unauthenticated, ErrCredentialRequired, false},
		{"denied", codes.PermissionDenied, 0, true},
		{"cancelled", codes.Canceled, 0, true},
	} {
		ref := []byte(tc.id + "-ref")
		out, err := call(tc.id, false, tc.id == "silent", ref, nil, nil)
		require.Nil(t, out)
		require.Equal(t, tc.code, status.Code(err))
		if tc.kind != 0 {
			require.ErrorIs(t, err, tc.kind)
		}
		checkVisit(tc.id, ref, false, tc.prompted)
	}
}
