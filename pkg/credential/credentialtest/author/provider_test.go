package author_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
)

const providerMarker = "private-fixture-9TrjV4"

func providerContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func providerOK(t *testing.T, step string, err error) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s did not complete", step)
	}
}

func TestProviderTypeHandlers(t *testing.T) {
	const typeID = "registry.robot/v1"
	meta := credential.Metadata{Type: typeID, IdentityLabel: "Release robot"}
	decl := credential.Type{ID: typeID, Extends: credential.TypeBearer,
		Validate: func(_ context.Context, m credential.Material) error {
			if token, err := credential.ReadBearer(m); err != nil || string(token) != providerMarker {
				return errors.New(providerMarker) // A native error must not escape either transport.
			}
			return nil
		},
		Describe: func(context.Context, credential.Material) (credential.Metadata, error) { return meta, nil },
		Import: func(_ context.Context, r credential.ImportRequest) (credential.ImportResult, error) {
			if r.Type != typeID || string(r.Document) != providerMarker {
				return credential.ImportResult{}, credential.ErrInvalidMaterial
			}
			return credential.ImportResult{Credentials: []credential.CredentialDraft{{Key: "release", Metadata: meta,
				Material: credential.Bearer(r.Document)}}, Connections: []credential.ConnectionDraft{{Plugin: "images",
				Label: "Registry", Slots: map[string]string{"login": "release"}}}}, nil
		},
	}
	h := credentialtest.Mount(t, "registry", credential.PluginOpts{Types: []credential.Type{decl}})
	ctx := providerContext(t)
	document := []byte(providerMarker)
	m := credential.Bearer(document)
	providerOK(t, "Validate", h.Validate(ctx, typeID, m))
	rejected := h.Validate(ctx, typeID, credential.Bearer([]byte("other")))
	if rejected == nil || strings.Contains(rejected.Error(), providerMarker) {
		t.Fatal("Validate did not return a sanitized native refusal")
	}
	description, err := h.Describe(ctx, typeID, m)
	providerOK(t, "Describe", err)
	if description.Type != typeID || description.IdentityLabel != meta.IdentityLabel {
		t.Fatal("Describe lost the candidate metadata")
	}
	drafts, err := h.Import(ctx, credential.ImportRequest{Type: typeID, Document: document})
	providerOK(t, "Import", err)
	if len(drafts.Credentials) != 1 || len(drafts.Connections) != 1 || drafts.Connections[0].Slots["login"] != "release" {
		t.Fatal("Import lost a draft or slot proposal")
	}
	token, readErr := credential.ReadBearer(drafts.Credentials[0].Material)
	if readErr != nil || !bytes.Equal(token, document) {
		t.Fatal("Import lost the protected draft material")
	}
	drafts.Credentials[0].Material.Wipe()
	if string(document) != providerMarker {
		t.Fatal("draft wipe changed the caller's import document")
	}
	h.AssertCalls(
		credentialtest.Call{Method: credentialtest.MethodValidate},
		credentialtest.Call{Method: credentialtest.MethodValidate},
		credentialtest.Call{Method: credentialtest.MethodDescribe},
		credentialtest.Call{Method: credentialtest.MethodImport},
	)
}

// TestProviderLifecycle is a provider-author example. Mount the real issuer
// callbacks, supply an upstream credential per attempt, and script the trusted
// prompt. Only the pending receipt crosses between attempts in the test driver.
// It runs against both hosts an issuer which declares revocation meets: the one
// every plugin meets today, which sends Revoke and Observe the issuer's private
// state, and the one which offers credential.revocation-handle.v1, which sends
// the revocation handle and no state. The issuer's own Revoke code reads its
// lease from one or the other, so a test which runs one host proves half of it.
func TestProviderLifecycle(t *testing.T) {
	for _, host := range []struct {
		name    string
		handles bool
	}{{"older host", false}, {"current host", true}} {
		t.Run(host.name, func(t *testing.T) {
			e := mountLoginExample(t, host.handles)
			ctx := providerContext(t)
			candidate := e.discover(ctx)
			e.requireInputAndInteraction(ctx)
			pending := e.promptIssue(ctx, candidate)
			first, handle := e.resumeIssue(ctx, pending)
			next := e.renew(ctx, first, handle)
			source := e.consume(ctx, next, handle)
			e.revoke(ctx, first, next, source)
			e.checkCalls()
			e.retire()
		})
	}
}

// Both Issue and Renew check the same sign-in contract, with distinct tickets,
// protected answers, issuer-private state and revocation handle for each upstream operation.
// The handle is a value of its own, never the state: Renew is sent the state, Revoke and Observe the handle.
type loginChallenge struct {
	prompt                        credential.Prompt
	ticket, answer, state, handle []byte
}

func (c loginChallenge) exchange(
	ctx context.Context, prompt func(context.Context, credential.Prompt) (credential.PromptDisposition, error),
	silent bool, pending, submitted, material []byte,
) (credential.IssueResult, error) {
	if len(pending) == 0 {
		if len(submitted) != 0 {
			return nil, credential.ErrInvalidMaterial
		}
		if _, err := prompt(ctx, c.prompt); err != nil {
			return nil, err
		}
		return credential.Pending{Handle: c.ticket, RetryAfter: time.Minute}, nil
	}
	if silent || !bytes.Equal(pending, c.ticket) || !bytes.Equal(submitted, c.answer) {
		return nil, credential.ErrInvalidMaterial
	}
	l := credential.Issued(credential.Bearer(material), credential.Static())
	l.Renewable, l.IssuerPrivateState, l.RevocationHandle = true, c.state, c.handle
	return l, nil
}

func presentedAnswer(challenge credential.Prompt, answer []byte) credentialtest.PromptReply {
	return credentialtest.PromptReply{Challenge: challenge, Disposition: credential.PromptPresented, Answer: answer}
}

type releaseIssuer struct {
	initial, renewal loginChallenge
	handles          bool // The mount offers credential.revocation-handle.v1.
	material         []byte
	mu               sync.Mutex
	ids              map[string]bool
	leaseHash        [sha256.Size]byte
	revoked          bool
}

func newReleaseIssuer() *releaseIssuer {
	form := credential.FormPrompt{Fields: []credential.Field{{Name: "otp", Required: true, Secret: true}}}
	loopback := credential.OpenURLPrompt{AuthorizationURI: "https://signin.example.test/start",
		LoopbackSession: "session-" + providerMarker}
	return &releaseIssuer{
		initial: loginChallenge{form, []byte("issue-" + providerMarker),
			[]byte("otp-" + providerMarker), []byte("first-" + providerMarker), []byte("lease-one-" + providerMarker)},
		renewal: loginChallenge{loopback, []byte("renew-" + providerMarker),
			[]byte("callback-" + providerMarker), []byte("second-" + providerMarker), []byte("lease-two-" + providerMarker)},
		material: []byte("derived-" + providerMarker), ids: make(map[string]bool),
	}
}

// Check what crossed the SDK without dumping a protected request or calling
// testing.T methods on a server goroutine.
func (s *releaseIssuer) fresh(id string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if id == "" || s.ids[id] {
		return false
	}
	s.ids[id] = true
	return true
}

// admitLease checks the lease a call names. Renew is sent the issuer's private state. Revoke and Observe are
// sent what the host they meet sends: the revocation handle and never the state where the mount offers
// credential.revocation-handle.v1 and this issuer declares revocation, the state and no handle otherwise.
func (s *releaseIssuer) admitLease(op credential.LeaseOperation, renew bool) bool {
	if !s.fresh(op.OperationID) || op.IssuerID != "login" || len(op.LeaseHandle) == 0 || len(op.Inputs) != 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	digest := sha256.Sum256(op.LeaseHandle)
	if s.leaseHash == ([sha256.Size]byte{}) {
		s.leaseHash = digest
	}
	c := s.initial
	if op.Revision == 2 {
		c = s.renewal
	} else if op.Revision != 1 {
		return false
	}
	byHandle := !renew && s.handles
	if byHandle {
		return s.leaseHash == digest && bytes.Equal(op.RevocationHandle, c.handle) && len(op.IssuerPrivateState) == 0
	}
	return s.leaseHash == digest && bytes.Equal(op.IssuerPrivateState, c.state) && len(op.RevocationHandle) == 0
}

func useLoginInput(ctx context.Context, input func(context.Context, string) (credential.Lease, error)) error {
	l, err := input(ctx, "upstream")
	if err != nil {
		return err
	}
	defer l.Wipe()
	token, err := credential.ReadBearer(l.Material)
	if err != nil || string(token) != providerMarker || l.Revision != 7 {
		return credential.ErrInvalidMaterial
	}
	return nil
}

func (s *releaseIssuer) issue(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
	if !s.fresh(r.OperationID) || r.CandidateKey != "release" || r.IssuerID != "login" || len(r.Inputs) != 0 {
		return nil, credential.ErrInvalidMaterial
	}
	if err := useLoginInput(ctx, r.Input); err != nil {
		return nil, err
	}
	return s.initial.exchange(ctx, r.Prompt, r.Silent, r.PendingHandle, r.ProtectedPromptAnswer, s.material)
}

func (s *releaseIssuer) renew(ctx context.Context, op credential.LeaseOperation) (credential.IssueResult, error) {
	if !s.admitLease(op, true) || op.Revision != 1 {
		return nil, credential.ErrInvalidMaterial
	}
	if err := useLoginInput(ctx, op.Input); err != nil {
		return nil, err
	}
	return s.renewal.exchange(ctx, op.Prompt, op.Silent, op.PendingHandle, op.ProtectedPromptAnswer, s.material)
}

func (s *releaseIssuer) observation(op credential.LeaseOperation, revoke bool) (credential.Observation, error) {
	if !s.admitLease(op, false) || len(op.ProtectedPromptAnswer) != 0 || len(op.PendingHandle) != 0 {
		return credential.Observation{}, credential.ErrInvalidMaterial
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	state := credential.ObservationActive
	if revoke {
		s.revoked = true
		state = credential.ObservationUnknown // Submitting a revoke is not proof.
	} else if s.revoked {
		state = credential.ObservationRevoked
	}
	return credential.Observation{Outcome: state, ObservedAt: time.Unix(1, 0)}, nil
}

func (s *releaseIssuer) declaration() credential.Issuer {
	meta := credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Release robot"}
	return credential.Issuer{ID: "login", Produces: credential.TypeBearer, Revocation: credential.Verified,
		Requires:    []credential.Slot{{Name: "upstream", Accepts: []string{credential.TypeBearer}}},
		Interaction: []credential.PromptKind{credential.KindFormMFA, credential.KindOpenURL},
		Discover:    credential.OneCandidate("release", meta),
		Issue:       s.issue,
		Renew:       s.renew,
		Observe: func(_ context.Context, op credential.LeaseOperation) (credential.Observation, error) {
			return s.observation(op, false)
		},
		Revoke: func(_ context.Context, op credential.LeaseOperation) (credential.Observation, error) {
			return s.observation(op, true)
		},
	}
}

type loginExample struct {
	t           *testing.T
	h           *credentialtest.Harness
	issuer      *releaseIssuer
	interactive credentialtest.Attempt
	projection  credential.Lease
}

func mountLoginExample(t *testing.T, handles bool) *loginExample {
	t.Helper()
	e := &loginExample{t: t, issuer: newReleaseIssuer()}
	e.issuer.handles = handles
	var options []credentialtest.Option
	if handles {
		options = append(options, credentialtest.WithFeatures(protocol.FeatureRevocationHandle))
	}
	e.h = credentialtest.Mount(t, "registry", credential.PluginOpts{
		Issuers: []credential.Issuer{e.issuer.declaration()},
		Slots:   []credential.Slot{{Name: "api", Accepts: []string{credential.TypeBearer}}},
	}, options...)
	inputs := map[string]credential.Lease{"upstream": {Type: credential.TypeBearer, Revision: 7,
		Expiry: credential.Static(), Handle: []byte("parent-" + providerMarker),
		Material: credential.Bearer([]byte(providerMarker))}}
	e.interactive = credentialtest.Attempt{Interactive: true, Inputs: inputs, Lease: &e.projection}
	t.Cleanup(func() {
		e.h.Retire() // Bind borrows the script until retirement.
		e.projection.Wipe()
	})
	return e
}

func (e *loginExample) discover(ctx context.Context) string {
	e.t.Helper()
	candidates, err := e.h.Discover(ctx, "login")
	providerOK(e.t, "Discover", err)
	if len(candidates) != 1 || candidates[0].Key != "release" ||
		candidates[0].Metadata.Type != credential.TypeBearer {
		e.t.Fatal("issuer did not discover its candidate")
	}
	return candidates[0].Key
}

func (e *loginExample) requireInputAndInteraction(ctx context.Context) {
	e.t.Helper()
	_, err := e.h.Issue(ctx, "login", "release", credentialtest.Attempt{})
	if !errors.Is(err, credential.ErrCredentialRequired) {
		e.t.Fatal("missing issuer input was not required")
	}
	_, err = e.h.Issue(ctx, "login", "release", credentialtest.Attempt{Inputs: e.interactive.Inputs})
	if !errors.Is(err, credential.ErrInteractionRequired) {
		e.t.Fatal("silent issue did not request interaction")
	}
	silentForm := credentialtest.Call{Method: credentialtest.MethodPrompt, Issuer: "login", Prompt: credential.KindFormMFA}
	if e.h.Count(silentForm) != 0 {
		e.t.Fatal("silent issue contacted the trusted prompt surface")
	}
}

func (e *loginExample) promptIssue(ctx context.Context, candidate string) credentialtest.IssuerResult {
	e.t.Helper()
	start := e.interactive
	c := e.issuer.initial
	start.Prompts = []credentialtest.PromptReply{presentedAnswer(c.prompt, c.answer)}
	pending, err := e.h.Issue(ctx, "login", candidate, start)
	providerOK(e.t, "interactive issue", err)
	if pending.Status != credential.StatusPendingApproval || pending.RetryAfter != time.Minute ||
		pending.Revision != 0 || e.projection.Material != nil || e.projection.Handle != nil {
		e.t.Fatal("issue did not return an unissued continuation")
	}
	if _, err = e.h.Resume(ctx, pending, credentialtest.Attempt{Inputs: start.Inputs}); err == nil {
		e.t.Fatal("silent resume was allowed to acquire a protected answer")
	}
	return pending
}

func (e *loginExample) checkFirstProjection() {
	e.t.Helper()
	p := &e.projection
	token, err := credential.ReadBearer(p.Material)
	if err != nil || !bytes.Equal(token, e.issuer.material) ||
		p.Revision != 1 || !p.Expiry.IsStatic() || !p.Renewable || p.Type != credential.TypeBearer ||
		p.Revocation != credential.Verified ||
		p.Issuer != (credential.IssuerRef{Plugin: "registry", Issuer: "login"}) ||
		len(p.ParentLeases) != 1 || !bytes.Equal(p.ParentLeases[0], e.interactive.Inputs["upstream"].Handle) {
		e.t.Fatal("issued projection lost its material, envelope, or input parent")
	}
}

func (e *loginExample) resumeIssue(
	ctx context.Context, pending credentialtest.IssuerResult,
) (credentialtest.IssuerResult, [sha256.Size]byte) {
	e.t.Helper()
	e.h.Advance(pending.RetryAfter)
	active, err := e.h.Resume(ctx, pending, e.interactive)
	providerOK(e.t, "issue resume", err)
	if active.Status != credential.StatusActive || active.Revision != 1 {
		e.t.Fatal("issue resume did not activate the first revision")
	}
	e.checkFirstProjection()
	if _, err = e.h.Issue(ctx, "login", "release", e.interactive); err == nil {
		e.t.Fatal("issuer overwrote a caller-owned lease destination")
	}
	handle := sha256.Sum256(e.projection.Handle)
	e.projection.Wipe() // The receipt still owns independent issuer operation state.
	if string(e.interactive.Inputs["upstream"].Handle) != "parent-"+providerMarker {
		e.t.Fatal("projection wipe reached caller-owned input handle")
	}
	if _, err = e.h.Resume(ctx, pending, e.interactive); err == nil {
		e.t.Fatal("spent pending receipt was accepted")
	}
	op, err := e.h.Observe(ctx, active)
	providerOK(e.t, "first observation", err)
	if op.Outcome != credential.ObservationActive {
		e.t.Fatal("grant was not observed active")
	}
	return active, handle
}

func (e *loginExample) renew(
	ctx context.Context, active credentialtest.IssuerResult, handle [sha256.Size]byte,
) credentialtest.IssuerResult {
	e.t.Helper()
	renew := e.interactive
	c := e.issuer.renewal
	renew.Prompts = []credentialtest.PromptReply{presentedAnswer(c.prompt, c.answer)}
	refresh, err := e.h.Renew(ctx, active, renew)
	providerOK(e.t, "renewal", err)
	if refresh.Status != credential.StatusPendingApproval || refresh.Revision != active.Revision {
		e.t.Fatal("renewal did not keep the current revision pending")
	}
	next, err := e.h.Resume(ctx, refresh, e.interactive)
	providerOK(e.t, "renewal resume", err)
	if next.Status != credential.StatusActive || next.Revision != 2 {
		e.t.Fatal("renewal resume did not publish the next revision")
	}
	if sha256.Sum256(e.projection.Handle) != handle || e.projection.Revision != next.Revision {
		e.t.Fatal("renewed projection changed handle or lost revision")
	}
	return next
}

// Explicitly bind the issued projection. A real consumer calls Get on its own
// source; the issuer receipt never acts as a second material cache.
func (e *loginExample) consume(
	ctx context.Context, next credentialtest.IssuerResult, handle [sha256.Size]byte,
) credential.Source {
	e.t.Helper()
	providerOK(e.t, "bind issued projection", e.h.Bind(ctx, map[string][]credential.Lease{"api": {e.projection}}))
	sourceSeen := make(chan credential.Source, 1)
	providerOK(e.t, "consume issued projection", e.h.Start(ctx, func(start context.Context) (func(), error) {
		s, err := credential.SourceFor(start, "api")
		if err != nil {
			return nil, err
		}
		l, err := s.Get(start)
		if err != nil {
			return nil, err
		}
		defer l.Wipe()
		if !bytes.Equal(l.Material["token"], e.issuer.material) || sha256.Sum256(l.Handle) != handle ||
			l.Revision != next.Revision || len(l.ParentLeases) != 1 ||
			!bytes.Equal(l.ParentLeases[0], e.interactive.Inputs["upstream"].Handle) {
			return nil, credential.ErrInvalidMaterial
		}
		select {
		case sourceSeen <- s:
		default:
			return nil, errors.New("duplicate consumer start")
		}
		return nil, nil //nolint:nilnil // This successful start has no native cleanup resource.
	}))
	select {
	case s := <-sourceSeen:
		return s
	default:
		e.t.Fatal("consumer start did not report its source")
		return nil
	}
}

func (e *loginExample) revoke(
	ctx context.Context, first, next credentialtest.IssuerResult, source credential.Source,
) {
	e.t.Helper()
	if _, err := e.h.Revoke(ctx, first); err == nil {
		e.t.Fatal("stale revision could revoke a renewed grant")
	}
	op, err := e.h.Revoke(ctx, next)
	providerOK(e.t, "revocation", err)
	if op.Outcome != credential.ObservationUnknown {
		e.t.Fatal("uncertain revoke was treated as a verified observation")
	}
	l, err := source.Get(ctx)
	l.Wipe()
	if !errors.Is(err, credential.ErrCredentialRequired) {
		e.t.Fatal("revocation did not stop delivery on the explicitly bound source")
	}
	op, err = e.h.Observe(ctx, next)
	providerOK(e.t, "verified observation", err)
	if op.Outcome != credential.ObservationRevoked {
		e.t.Fatal("issuer did not confirm revocation")
	}
	if _, err = e.h.Observe(ctx, next); err == nil {
		e.t.Fatal("confirmed revocation left its receipt live")
	}
}

func (e *loginExample) checkCalls() {
	e.t.Helper()
	check := func(count int, call credentialtest.Call) {
		e.t.Helper()
		if e.h.Count(call) != count {
			e.t.Fatal("provider lifecycle had unexpected calls")
		}
	}
	check(4, credentialtest.Call{Method: credentialtest.MethodIssue, Issuer: "login"})
	check(1, credentialtest.Call{Method: credentialtest.MethodPrompt, Issuer: "login", Prompt: credential.KindFormMFA})
	check(2, credentialtest.Call{Method: credentialtest.MethodRenew, Issuer: "login", Revision: 1})
	check(1, credentialtest.Call{Method: credentialtest.MethodPrompt, Issuer: "login", Prompt: credential.KindOpenURL})
	check(1, credentialtest.Call{Method: credentialtest.MethodRevoke, Issuer: "login", Revision: 2})
	check(5, credentialtest.Call{Method: credentialtest.MethodGet, Slot: "upstream", Revision: 7})
}

func (e *loginExample) retire() {
	e.t.Helper()
	e.h.Retire()
	i, r := e.issuer.initial, e.issuer.renewal
	for _, original := range [][]byte{e.issuer.material, i.ticket, r.ticket, i.state, r.state, i.handle, r.handle,
		i.answer, r.answer,
		e.interactive.Inputs["upstream"].Material["token"], e.projection.Material["token"]} {
		if !bytes.Contains(original, []byte(providerMarker)) {
			e.t.Fatal("terminal cleanup cleared caller-owned fixture bytes")
		}
	}
	if strings.Contains(fmt.Sprint(e.h.Calls()), providerMarker) {
		e.t.Fatal("call history disclosed protected content")
	}
}

func TestScriptedPromptOutcomes(t *testing.T) {
	device := credential.DeviceCodePrompt{VerificationURI: "https://signin.example.test/device", UserCode: providerMarker}
	approval := credential.ApprovalPendingPrompt{}
	browser := credential.OpenURLPrompt{AuthorizationURI: "https://signin.example.test/start",
		LoopbackSession: providerMarker}
	form := credential.FormPrompt{Fields: []credential.Field{{Name: "otp", Required: true, Secret: true}}}
	prompts := []credential.Prompt{device, approval, browser, form}
	kinds := []credential.PromptKind{credential.KindDeviceCode, credential.KindApprovalPending,
		credential.KindOpenURL, credential.KindFormMFA}
	meta := credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Signer"}
	var trace challengeTrace
	issuer := credential.Issuer{ID: "sign", Produces: credential.TypeBearer,
		Revocation: credential.TTLBound, Interaction: kinds,
		Discover: func(context.Context) ([]credential.Candidate, error) {
			return []credential.Candidate{{Key: "sign", Metadata: meta}, {Key: "ignore-refusal", Metadata: meta}}, nil
		},
		Issue: promptSequence(prompts, func(candidate string, index int) {
			trace.mu.Lock()
			trace.reached = append(trace.reached, tracedChallenge{candidate, index})
			trace.mu.Unlock()
		}),
	}
	h := credentialtest.Mount(t, "registry", credential.PluginOpts{Issuers: []credential.Issuer{issuer}})
	ctx := providerContext(t)
	_, err := h.Discover(ctx, "sign")
	providerOK(t, "discovery of both candidates", err)
	replies := make([]credentialtest.PromptReply, len(prompts))
	for i, p := range prompts {
		replies[i] = credentialtest.PromptReply{Challenge: p, Disposition: credential.PromptPresented}
	}
	_, err = h.Issue(ctx, "sign", "sign", credentialtest.Attempt{Interactive: true, Prompts: replies})
	providerOK(t, "four authorized challenges", err)
	for _, kind := range kinds {
		if h.Count(credentialtest.Call{Method: credentialtest.MethodPrompt, Issuer: "sign", Prompt: kind}) != 1 {
			t.Fatal("missing declared prompt callback")
		}
	}
	wrongSession := credential.OpenURLPrompt{AuthorizationURI: browser.AuthorizationURI, LoopbackSession: "different"}
	for _, tc := range []struct {
		name  string
		step  credentialtest.PromptReply
		index int
		class error
	}{
		{"refused", credentialtest.PromptReply{Challenge: approval, Disposition: credential.PromptDenied}, 1, nil},
		{"cancelled", credentialtest.PromptReply{Challenge: device, Disposition: credential.PromptCancelled},
			0, context.Canceled},
		{"timeout", credentialtest.PromptReply{Challenge: browser, Timeout: true}, 2, context.DeadlineExceeded},
		{"wrong-session", presentedAnswer(wrongSession, []byte(providerMarker)), 2, nil},
		{"answer-to-device", presentedAnswer(device, []byte(providerMarker)), 0, nil},
		{"answer-to-approval", presentedAnswer(approval, []byte(providerMarker)), 1, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lease credential.Lease
			steps := append(slices.Clone(replies[:tc.index]), tc.step)
			a := credentialtest.Attempt{Interactive: true, Prompts: steps, Lease: &lease}
			requireRefusalAtChallenge(ctx, t, h, &trace, a, &lease, tc.index, tc.class)
		})
	}
}

// Each refusal must stop this very invocation at its intended challenge: a harness which
// accepted the wrong one would let the issuer go on to the next challenge.
func requireRefusalAtChallenge(
	ctx context.Context, t *testing.T, h *credentialtest.Harness, trace *challengeTrace,
	a credentialtest.Attempt, lease *credential.Lease, index int, class error,
) {
	t.Helper()
	for _, key := range []string{"sign", "ignore-refusal"} {
		trace.reset()
		result, refusal := h.Issue(ctx, "sign", key, a)
		if refusal == nil || result != (credentialtest.IssuerResult{}) ||
			lease.Material != nil || lease.Handle != nil || strings.Contains(refusal.Error(), providerMarker) ||
			class != nil && !errors.Is(refusal, class) {
			t.Fatal("prompt failure became a grant, lost its class, or disclosed protected data")
		}
		want := make([]tracedChallenge, index+1)
		for i := range want {
			want[i] = tracedChallenge{key, i}
		}
		if got := trace.snapshot(); !slices.Equal(got, want) {
			t.Fatalf("issuer reached challenges %v for %q, want exactly %v", got, key, want)
		}
	}
}

// What one issuer invocation attempted: which candidate, and which challenge of the script.
type tracedChallenge struct {
	candidate string
	index     int
}

type challengeTrace struct {
	mu      sync.Mutex
	reached []tracedChallenge
}

func (c *challengeTrace) reset() {
	c.mu.Lock()
	c.reached = nil
	c.mu.Unlock()
}

func (c *challengeTrace) snapshot() []tracedChallenge {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.reached)
}

func promptSequence(
	challenges []credential.Prompt, reached func(candidate string, index int),
) func(context.Context, credential.IssueRequest) (credential.IssueResult, error) {
	return func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
		if len(r.ProtectedPromptAnswer) != 0 {
			return nil, credential.ErrInvalidMaterial
		}
		for i, challenge := range challenges {
			reached(r.CandidateKey, i)
			if _, err := r.Prompt(ctx, challenge); err != nil {
				if r.CandidateKey == "ignore-refusal" {
					break // The host must still refuse this result.
				}
				return nil, err
			}
		}
		return credential.Issued(credential.Bearer([]byte(providerMarker)), credential.Static()), nil
	}
}

func TestPendingOwnershipAndPolling(t *testing.T) {
	form := credential.FormPrompt{Fields: []credential.Field{{Name: "otp", Required: true, Secret: true}}}
	meta := credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Signer"}
	issuer := credential.Issuer{ID: "sign", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Interaction: []credential.PromptKind{credential.KindFormMFA},
		Discover: func(context.Context) ([]credential.Candidate, error) {
			return []credential.Candidate{{Key: "first", Metadata: meta}, {Key: "second", Metadata: meta},
				{Key: "poll", Metadata: meta}}, nil
		},
		Issue: func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			ticket := "ticket-" + r.CandidateKey + providerMarker
			if len(r.PendingHandle) == 0 {
				if r.CandidateKey != "poll" {
					if _, err := r.Prompt(ctx, form); err != nil {
						return nil, err
					}
				}
				return credential.Pending{Handle: []byte(ticket), RetryAfter: time.Minute}, nil
			}
			if string(r.PendingHandle) != ticket || r.CandidateKey != "poll" &&
				(r.Silent || string(r.ProtectedPromptAnswer) != r.CandidateKey+providerMarker) {
				return nil, credential.ErrInvalidMaterial
			}
			return credential.Issued(credential.Bearer([]byte(providerMarker)), credential.Static()), nil
		},
	}
	opts := credential.PluginOpts{Issuers: []credential.Issuer{issuer}}
	h, other := credentialtest.Mount(t, "signer", opts), credentialtest.Mount(t, "signer", opts)
	ctx := providerContext(t)
	_, discoverErr := h.Discover(ctx, "sign")
	providerOK(t, "discovery of every candidate", discoverErr)
	begin := func(key string) credentialtest.IssuerResult {
		t.Helper()
		answer := []byte(key + providerMarker)
		p, err := h.Issue(ctx, "sign", key, credentialtest.Attempt{Interactive: true, Prompts: []credentialtest.PromptReply{
			{Challenge: form, Disposition: credential.PromptPresented, Answer: answer},
		}})
		providerOK(t, "separate form challenge", err)
		clear(answer) // The host sealed its own copy, not this caller's storage.
		return p
	}
	a, b := begin("first"), begin("second")
	resume := credentialtest.Attempt{Interactive: true}
	if _, err := other.Resume(ctx, a, resume); err == nil || len(other.Calls()) != 0 {
		t.Fatal("another mount accepted a foreign continuation")
	}
	tampered := a
	tampered.Revision++
	if _, err := h.Resume(ctx, tampered, resume); err == nil {
		t.Fatal("a modified receipt spent the original continuation")
	}
	_, err := h.Resume(ctx, b, resume)
	providerOK(t, "second form resume", err)
	_, err = h.Resume(ctx, a, resume)
	providerOK(t, "first form resume", err)

	p, err := h.Issue(ctx, "sign", "poll", credentialtest.Attempt{})
	providerOK(t, "start silent poll", err)
	if _, err = h.Resume(ctx, p, credentialtest.Attempt{}); err == nil {
		t.Fatal("unattended resume ignored the retry hint")
	}
	h.Advance(p.RetryAfter)
	_, err = h.Resume(ctx, p, credentialtest.Attempt{})
	providerOK(t, "eligible silent poll", err)
	p, err = h.Issue(ctx, "sign", "poll", credentialtest.Attempt{})
	providerOK(t, "start expiring poll", err)
	h.Advance(time.Hour)
	if _, err = h.Resume(ctx, p, credentialtest.Attempt{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal("expired pending work could be resumed")
	}
	if _, err = h.Resume(ctx, p, credentialtest.Attempt{}); err == nil {
		t.Fatal("timed-out continuation remained valid")
	}
}

func TestConcurrentResumeCancellation(t *testing.T) {
	entered, exited := make(chan struct{}), make(chan struct{})
	var enter sync.Once
	issuer := credential.Issuer{ID: "sign", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Discover: credential.OneCandidate("poll", credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Signer"}),
		Issue: func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			if len(r.PendingHandle) == 0 {
				return credential.Pending{Handle: []byte(providerMarker), RetryAfter: time.Minute}, nil
			}
			first := false
			enter.Do(func() {
				first = true
				close(entered)
			})
			if !first {
				return nil, credential.ErrInvalidMaterial
			}
			defer close(exited)
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
	h := credentialtest.Mount(t, "signer", credential.PluginOpts{Issuers: []credential.Issuer{issuer}})
	ctx := providerContext(t)
	_, err := h.Discover(ctx, "sign")
	providerOK(t, "discovery", err)
	p, err := h.Issue(ctx, "sign", "poll", credentialtest.Attempt{})
	providerOK(t, "start pending issue", err)
	h.Advance(p.RetryAfter)
	call, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	var resumeErr error
	var lease credential.Lease
	go func() {
		defer close(done)
		_, resumeErr = h.Resume(call, p, credentialtest.Attempt{Lease: &lease})
	}()
	defer func() {
		cancel()
		waitProviderEvent(t, done, "cancelled resume worker exit")
	}()
	waitProviderEvent(t, entered, "issuer resume entry")
	defer func() {
		cancel()
		waitProviderEvent(t, exited, "native issuer cancellation")
	}()
	if _, err = h.Resume(ctx, p, credentialtest.Attempt{}); err == nil {
		t.Fatal("a concurrent caller also spent the pending receipt")
	}
	cancel()
	waitProviderEvent(t, done, "cancelled resume reply")
	if h.Count(credentialtest.Call{Method: credentialtest.MethodIssue, Issuer: "sign"}) != 2 {
		t.Fatal("concurrent resume repeated the upstream call")
	}
	if !errors.Is(resumeErr, context.Canceled) || lease.Material != nil || lease.Handle != nil {
		t.Fatal("cancelled resume delivered protected state or lost cancellation")
	}
	if _, err = h.Resume(ctx, p, credentialtest.Attempt{}); err == nil {
		t.Fatal("cancelled resume restored a spent continuation")
	}
}

func waitProviderEvent(t *testing.T, ch <-chan struct{}, event string) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	select {
	case <-ch:
	case <-timer.C:
		t.Fatalf("missed %s", event)
	}
}

func TestExpiredIssuerInputWithholdsFinalProjection(t *testing.T) {
	grant := []byte("output-" + providerMarker)
	advance := make(chan func(), 1)
	issuer := credential.Issuer{ID: "sign", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Requires: []credential.Slot{{Name: "parent", Accepts: []string{credential.TypeBearer}}},
		Discover: credential.OneCandidate("sign", credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Signer"}),
		Issue: func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			l, err := r.Input(ctx, "parent")
			if err != nil {
				return nil, err
			}
			defer l.Wipe()
			select {
			case tick := <-advance:
				tick() // Expire this input after the issuer actually received it.
			default:
				return nil, credential.ErrInvalidMaterial
			}
			return credential.Issued(credential.Bearer(grant), credential.Static()), nil
		},
	}
	h := credentialtest.Mount(t, "signer", credential.PluginOpts{Issuers: []credential.Issuer{issuer}})
	if _, err := h.Discover(providerContext(t), "sign"); err != nil {
		t.Fatal("discovery did not complete")
	}
	advance <- func() { h.Advance(time.Minute) }
	input := []byte("input-" + providerMarker)
	var out credential.Lease
	result, err := h.Issue(providerContext(t), "sign", "sign", credentialtest.Attempt{Lease: &out,
		Inputs: map[string]credential.Lease{"parent": {Type: credential.TypeBearer, Material: credential.Bearer(input),
			Expiry: credential.Until(h.Now().Add(time.Minute))}}})
	if !errors.Is(err, credential.ErrLeaseExpired) || result != (credentialtest.IssuerResult{}) ||
		out.Material != nil || out.Handle != nil {
		t.Fatal("late issue handed off a grant after its authorized input expired")
	}
	if string(input) != "input-"+providerMarker || string(grant) != "output-"+providerMarker {
		t.Fatal("abandoned issue wiped the author's storage")
	}
}

func TestProviderScriptRendering(t *testing.T) {
	browser := credential.OpenURLPrompt{AuthorizationURI: providerMarker, LoopbackSession: providerMarker}
	r := credentialtest.PromptReply{Challenge: browser, Answer: []byte(providerMarker)}
	a := credentialtest.Attempt{Prompts: []credentialtest.PromptReply{r}, Inputs: map[string]credential.Lease{
		providerMarker: {Handle: []byte(providerMarker), Material: credential.Bearer([]byte(providerMarker))},
	}}
	for _, value := range []any{r, a} {
		data, err := json.Marshal(value)
		if err != nil || string(data) != `"[REDACTED]"` || fmt.Sprintf("%#v %+v", value, value) != "[REDACTED] [REDACTED]" {
			t.Fatal("provider script rendering was not redacted")
		}
		var b bytes.Buffer
		slog.New(slog.NewJSONHandler(&b, nil)).Info("fixture", "script", value)
		if strings.Contains(b.String(), providerMarker) || !strings.Contains(b.String(), "[REDACTED]") {
			t.Fatal("structured log did not redact the provider script")
		}
		b.Reset()
		if err = gob.NewEncoder(&b).Encode(value); err == nil || strings.Contains(err.Error(), providerMarker) {
			t.Fatal("gob accepted the provider script or exposed its protected contents")
		}
	}
}
