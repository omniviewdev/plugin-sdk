package credentialtest_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/internal/credentialwire/channel"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/internal/instanceclock"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/internal/testbroker"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
)

// A host with no source to offer. The issuer under test needs no callback.
type bareHost struct{}

var errNoSource = errors.New("this host holds no sources")

func (bareHost) Get(context.Context, []byte, []credential.Claim) (credential.Lease, error) {
	return credential.Lease{}, errNoSource
}

func (bareHost) Invalidate(context.Context, []byte, []byte, uint64, credential.RejectionReason) error {
	return errNoSource
}

func (bareHost) Watch(
	context.Context, []byte, []credential.Claim,
) (credential.Replacement, credential.ReplacementStream, error) {
	return credential.Replacement{}, nil, errNoSource
}

func (bareHost) Prompt(context.Context, string, credential.Prompt) (credential.PromptDisposition, error) {
	return credential.PromptPresented, nil
}

// realClockHost is the same SDK transports, broker, mutual TLS, observers and
// admission that Mount builds, with NO clock override on either peer: the path
// a production host takes. It exists only so the harness can be compared with it.
// service answers the plugin's callbacks, as a host's own bound sources would.
func realClockHost(
	t *testing.T, owner string, opts credential.PluginOpts, service credential.HostService,
) *credential.PluginClient {
	t.Helper()
	return twinHost(t, owner, opts, service, nil)
}

// twinHost is realClockHost with both peers on fake, when the comparison needs to move time: the same
// clock Mount gives its peers, and nothing else of the harness.
func twinHost(
	t *testing.T, owner string, opts credential.PluginOpts, service credential.HostService, fake *timeutil.FakeClock,
) *credential.PluginClient {
	t.Helper()
	manager, err := credential.NewManager(owner, opts)
	if err != nil {
		t.Fatal("could not register the twin plugin")
	}
	server, host := &credential.Plugin{Impl: manager}, &credential.Plugin{}
	log := logging.NewNop()
	var clock timeutil.Clock = timeutil.RealClock{}
	if fake != nil {
		instanceclock.Set(server, fake)
		instanceclock.Set(host, fake)
		clock = fake
	}
	hostTLS := testbroker.Identity(t, "twin", clock)
	pluginTLS := testbroker.Identity(t, "twin", clock)
	hostTLS.RootCAs, hostTLS.ClientCAs, pluginTLS.RootCAs, pluginTLS.ClientCAs =
		pluginTLS.RootCAs, pluginTLS.RootCAs, hostTLS.RootCAs, hostTLS.RootCAs
	pair := testbroker.Open(t, testbroker.Config{Name: credential.PluginID, Server: server, Client: host,
		HostTLS: hostTLS, PluginTLS: pluginTLS, Dial: append(sdk.GRPCDialOptionsWithLogger(log), host.GRPCDialOption()),
		NewServer: func(options []grpc.ServerOption) *grpc.Server {
			return sdk.GRPCServerFactoryWithLogger(log, append(options, grpc.StatsHandler(channel.ConnectionObserver{})))
		}})
	dispensed, err := pair.RPC.Dispense(credential.PluginID)
	if err != nil {
		t.Fatal("could not dispense the twin client")
	}
	client, ok := dispensed.(*credential.PluginClient)
	if !ok {
		t.Fatal("the twin did not dispense a credential client")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	features := []protocol.Feature{protocol.FeatureMaterial, protocol.FeatureTypes, protocol.FeatureIssuers,
		protocol.FeatureSlots, protocol.FeatureHostCallback, protocol.FeaturePrompt}
	if _, err = client.Negotiate(ctx, features); err != nil {
		t.Fatal("the twin did not negotiate")
	}
	if _, err = client.Declarations(ctx, owner); err != nil {
		t.Fatal("the twin declarations did not match")
	}
	stop, err := client.ServeCredentials(ctx, service)
	if err != nil {
		t.Fatal("the twin did not finish its authenticated bind")
	}
	t.Cleanup(func() { stop(); _ = server.Close(); pair.Close() })
	return client
}

// The author API gives an issuer no clock, so issuer code under test reads
// time.Now. The harness mounts on the wall-clock instant, so such an issuer is
// judged as a production host judges it. The same issuer runs on the harness
// and on a twin with no clock override: both must refuse an expired lease and
// both must accept a valid one within its maximum lifetime.
func TestIssuerUsingWallClockIsJudgedLikeAProductionHost(t *testing.T) {
	meta := credential.Metadata{Type: credential.TypeBearer, IdentityLabel: "Clock"}
	opts := credential.PluginOpts{Issuers: []credential.Issuer{{
		ID: "clock", Produces: credential.TypeBearer, Revocation: credential.TTLBound,
		Discover: func(context.Context) ([]credential.Candidate, error) {
			return []credential.Candidate{{Key: "expired", Metadata: meta}, {Key: "valid", Metadata: meta}}, nil
		},
		Issue: func(_ context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			switch r.CandidateKey {
			case "expired":
				return credential.Issued(credential.Bearer([]byte("token")), credential.Until(time.Now().Add(-time.Hour))), nil
			case "valid":
				return credential.Issued(credential.Bearer([]byte("token")), credential.Until(time.Now().Add(30*time.Second))), nil
			default:
				return nil, credential.ErrInvalidMaterial
			}
		},
	}}}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	harness := credentialtest.Mount(t, "twin", opts)
	twin := realClockHost(t, "twin", opts, bareHost{})
	if _, err := harness.Discover(ctx, "clock"); err != nil {
		t.Fatal("the harness could not discover its candidates")
	}
	for i, tc := range []struct {
		key    string
		accept bool
	}{{"expired", false}, {"valid", true}} {
		_, harnessErr := harness.Issue(ctx, "clock", tc.key, credentialtest.Attempt{MaxTTL: time.Minute})
		result, twinErr := twin.Issue(ctx, credential.IssueRequest{IssuerID: "clock", CandidateKey: tc.key,
			OperationID: fmt.Sprintf("twin-%d", i), Silent: true, MaxTTL: time.Minute})
		if issued, ok := result.(credential.IssuedLease); ok {
			issued.Material.Wipe()
		}
		if (harnessErr == nil) != tc.accept || (twinErr == nil) != tc.accept {
			t.Fatalf("%s lease: accepted by harness=%t twin=%t, want both %t",
				tc.key, harnessErr == nil, twinErr == nil, tc.accept)
		}
		if !tc.accept && status.Code(harnessErr) != status.Code(twinErr) {
			t.Fatalf("%s lease: harness and twin refused it differently", tc.key)
		}
	}
}

// A declared input the test leaves out is not delivered, as a host may leave it. The issuer's own
// handling decides and the SDK's adapter judges the outcome, so the harness must agree with the same
// issuers behind a real adapter: success, failure and the failure's class.
func TestMissingDeclaredInputIsJudgedLikeTheRealAdapter(t *testing.T) {
	derived := func() (credential.IssueResult, error) {
		return credential.Issued(credential.Bearer([]byte("derived")), credential.Static()), nil
	}
	declare := func(
		id string, issue func(context.Context, credential.IssueRequest) (credential.IssueResult, error),
	) credential.Issuer {
		return credential.Issuer{ID: id, Produces: credential.TypeBearer, Revocation: credential.TTLBound,
			Requires: []credential.Slot{{Name: "parent", Accepts: []string{credential.TypeBearer}}},
			Discover: credential.OneCandidate("only", credential.Metadata{Type: credential.TypeBearer, IdentityLabel: id}),
			Issue:    issue}
	}
	opts := credential.PluginOpts{Issuers: []credential.Issuer{
		declare("fallback", func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			l, err := r.Input(ctx, "parent")
			if err == nil {
				l.Wipe()
			} else if !errors.Is(err, credential.ErrCredentialRequired) {
				return nil, err
			}
			return derived()
		}),
		declare("strict", func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			l, err := r.Input(ctx, "parent")
			if err != nil {
				return nil, err
			}
			l.Wipe()
			return derived()
		}),
		declare("swallow", func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			l, err := r.Input(ctx, "parent")
			if err != nil {
				return nil, errors.New("parent is not configured")
			}
			l.Wipe()
			return derived()
		}),
		declare("ignore", func(ctx context.Context, r credential.IssueRequest) (credential.IssueResult, error) {
			if l, err := r.Input(ctx, "parent"); err == nil {
				l.Wipe()
			}
			return derived() // Returns a lease although its declared input failed.
		}),
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	harness := credentialtest.Mount(t, "twin", opts)
	twin := realClockHost(t, "twin", opts, bareHost{})
	ids := []string{"fallback", "strict", "swallow", "ignore"}
	for _, id := range ids {
		if _, err := harness.Discover(ctx, id); err != nil {
			t.Fatal("the harness could not discover its candidates")
		}
	}
	outcome := make(map[string]bool)
	for i, id := range ids {
		_, harnessErr := harness.Issue(ctx, id, "only", credentialtest.Attempt{})
		result, twinErr := twin.Issue(ctx, credential.IssueRequest{IssuerID: id, CandidateKey: "only",
			OperationID: fmt.Sprintf("missing-%d", i), Silent: true})
		if issued, ok := result.(credential.IssuedLease); ok {
			issued.Material.Wipe()
		}
		outcome[id] = harnessErr == nil
		if (harnessErr == nil) != (twinErr == nil) || status.Code(harnessErr) != status.Code(twinErr) ||
			errors.Is(harnessErr, credential.ErrCredentialRequired) != errors.Is(twinErr, credential.ErrCredentialRequired) {
			t.Fatalf("%s: harness class %s, real adapter class %s", id, status.Code(harnessErr), status.Code(twinErr))
		}
		t.Logf("%s: both ended with %s", id, status.Code(harnessErr))
	}
	if !outcome["fallback"] || outcome["strict"] || outcome["swallow"] {
		t.Fatal("the shared outcomes are not the ones the issuers' own handling implies")
	}
}

// leaseHost hands the SDK's adapter a lease for every input reference, whatever is wrong with it: a host
// which holds a lease and gives it out. The adapter is what judges it. Each reply is built anew, so no
// reply shares material with the lease the harness was given or with an earlier reply.
type leaseHost struct {
	bareHost
	mu    sync.Mutex
	build func() credential.Lease
}

func (h *leaseHost) set(build func() credential.Lease) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.build = build
}

func (h *leaseHost) Get(context.Context, []byte, []credential.Claim) (credential.Lease, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.build(), nil
}

// inputModes are the two ways an issuer treats its input: it never fetches it, or it fetches it and returns
// the failure. Both must end the same way on the harness and behind the real adapters.
func inputModes() []string { return []string{"never", "fetch"} }

// class names the gRPC class of err and every SDK sentinel it matches, so that two worlds are compared by
// what a caller can observe: the class and the errors.Is answers.
func class(err error) string {
	if err == nil {
		return "ok"
	}
	parts := []string{status.Code(err).String()}
	for _, s := range []struct {
		name string
		err  error
	}{
		{"ErrLeaseExpired", credential.ErrLeaseExpired}, {"ErrInvalidMaterial", credential.ErrInvalidMaterial},
		{"ErrCredentialRequired", credential.ErrCredentialRequired}, {"ErrAccessRequired", credential.ErrAccessRequired},
		{"ErrUnknownSlot", credential.ErrUnknownSlot}, {"ErrSourceRetired", credential.ErrSourceRetired},
		{"ErrInteractionRequired", credential.ErrInteractionRequired},
	} {
		if errors.Is(err, s.err) {
			parts = append(parts, s.name)
		}
	}
	return strings.Join(parts, "+")
}

// The SDK's host adapter judges an issuer input only when the issuer fetches it: a wrong type, malformed
// or missing material, an expired or overlong lease, a missing expiry, an undefined revocation class, a
// handle or a parent list the wire refuses, a hint beyond the expiry and the rest of the table below are
// all refused then, with the Internal class, and not before. The harness must not refuse any of them before
// it dispatches. The same two issuers run on the harness and on a twin whose host hands out the same lease,
// and must end the same way in both: the issuer which never fetches the input runs and succeeds, the one
// which fetches it runs and is refused with the same class. The rows without a defect are the controls, the
// edges which a stricter harness could wrongly refuse. Both worlds read frozen clocks at the same instant.
func TestDefectiveInputIsJudgedLikeTheRealAdapter(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	w := mountWorlds(ctx, t, timeutil.NewFakeClock(), timeutil.NewFakeClock())
	now := w.twinClock.Now()
	for k, kind := range defectKinds(now) {
		t.Run(kind.name, func(t *testing.T) {
			build := func() credential.Lease {
				lease := soundInput()
				kind.defect(&lease)
				return lease
			}
			w.host.set(build)
			for _, mode := range inputModes() {
				harnessErr, twinErr := w.issue(ctx, mode, fmt.Sprintf("defect-%d-%s", k, mode), build())
				w.ranOnce(t, mode, "the attempt")
				want := "ok"
				if mode == "fetch" && kind.defective {
					want = codes.Internal.String()
				}
				if class(harnessErr) != want || class(twinErr) != want {
					t.Fatalf("issuer %q: harness %s, real adapter %s, want both %s",
						mode, class(harnessErr), class(twinErr), want)
				}
			}
		})
	}
}

// soundInput is a lease with no defect, which a defect kind then breaks.
func soundInput() credential.Lease {
	return credential.Lease{Type: credential.TypeBearer, Material: credential.Bearer([]byte("secret")),
		Handle: []byte("twin-input-handle"), Revision: 1, Expiry: credential.Static(),
		Issuer: credential.IssuerRef{Plugin: "twin", Issuer: "script"}, Revocation: credential.TTLBound}
}

// defectKind is one way an issuer input can be defective, applied to an otherwise valid lease. A kind
// which is not defective is a control: an edge of what the SDK accepts, which must not be refused either.
type defectKind struct {
	name      string
	defective bool
	defect    func(*credential.Lease)
}

// defectKinds has one row for every rule the SDK's adapter applies to an input at fetch, and for every
// edge of one: the harness has code of its own about inputs (the script, the identity pin, the revision
// reserve, the lifetime snapshot), and each row is a way for that code to refuse what the adapter accepts.
func defectKinds(now time.Time) []defectKind {
	long := func(n int) []byte { return bytes.Repeat([]byte("h"), n) }
	parents := func(n int) [][]byte {
		out := make([][]byte, n)
		for i := range out {
			out[i] = []byte(fmt.Sprintf("twin-parent-%d", i))
		}
		return out
	}
	return []defectKind{
		{"no defect", false, func(*credential.Lease) {}},
		{"expiry unknown until rejected", false, func(l *credential.Lease) { l.Expiry = credential.UnknownUntilRejected() }},
		{"finite expiry within MaxTTL", false, func(l *credential.Lease) {
			l.Expiry, l.MaxTTL = credential.Until(now.Add(30*time.Second)), time.Minute
		}},
		{"renew-after hint before expiry", false, func(l *credential.Lease) {
			l.Expiry, l.RenewAfter = credential.Until(now.Add(time.Hour)), now.Add(time.Minute)
		}},
		{"one parent", false, func(l *credential.Lease) { l.ParentLeases = parents(1) }},
		{"sixteen parents", false, func(l *credential.Lease) { l.ParentLeases = parents(16) }},
		{"512-byte handle", false, func(l *credential.Lease) { l.Handle = long(512) }},
		{"revision MaxUint64", false, func(l *credential.Lease) { l.Revision = math.MaxUint64 }},
		{"wrong type", true, func(l *credential.Lease) {
			l.Type, l.Material = credential.TypeBasic, credential.Basic([]byte("user"), []byte("pass"))
		}},
		{"empty type", true, func(l *credential.Lease) { l.Type = "" }},
		{"undeclared type", true, func(l *credential.Lease) { l.Type = "twin/unknown" }},
		{"undefined revocation class", true, func(l *credential.Lease) { l.Revocation = "not-a-class" }},
		{"malformed material", true, func(l *credential.Lease) { l.Material = credential.Bearer(nil) }},
		{"material missing", true, func(l *credential.Lease) { l.Material = nil }},
		{"material with an undeclared field", true, func(l *credential.Lease) {
			l.Material = credential.Material{"token": []byte("t"), "extra": []byte("x")}
		}},
		{"too many material fields", true, func(l *credential.Lease) {
			l.Material = credential.Material{}
			for i := range 33 {
				l.Material[fmt.Sprintf("f%02d", i)] = []byte("v")
			}
		}},
		{"oversized material field", true, func(l *credential.Lease) {
			l.Material = credential.Bearer(bytes.Repeat([]byte("t"), 64<<10+1))
		}},
		{"expired", true, func(l *credential.Lease) { l.Expiry = credential.Until(now.Add(-time.Hour)) }},
		{"overlong lease", true, func(l *credential.Lease) {
			l.MaxTTL, l.Expiry = time.Minute, credential.Until(now.Add(time.Hour))
		}},
		{"unspecified expiry", true, func(l *credential.Lease) { l.Expiry = credential.Expiry{} }},
		{"negative MaxTTL", true, func(l *credential.Lease) {
			l.Expiry, l.MaxTTL = credential.Until(now.Add(time.Hour)), -time.Second
		}},
		{"MaxTTL without a finite expiry", true, func(l *credential.Lease) { l.MaxTTL = time.Minute }},
		{"renew-after hint beyond expiry", true, func(l *credential.Lease) {
			l.Expiry, l.RenewAfter = credential.Until(now.Add(time.Minute)), now.Add(time.Hour)
		}},
		{"handle too long", true, func(l *credential.Lease) { l.Handle = long(513) }},
		{"too many parents", true, func(l *credential.Lease) { l.ParentLeases = parents(17) }},
		{"empty parent handle", true, func(l *credential.Lease) { l.ParentLeases = [][]byte{{}} }},
		{"parent is the lease itself", true, func(l *credential.Lease) { l.ParentLeases = [][]byte{bytes.Clone(l.Handle)} }},
		{"parent handle too long", true, func(l *credential.Lease) { l.ParentLeases = [][]byte{long(513)} }},
		{"issuer reference without an issuer", true, func(l *credential.Lease) {
			l.Issuer = credential.IssuerRef{Plugin: "twin"}
		}},
		{"issuer reference without a plugin", true, func(l *credential.Lease) {
			l.Issuer = credential.IssuerRef{Issuer: "script"}
		}},
	}
}

// defectRuns declares the two issuers of the comparison and counts how often each ran. A hook set with
// during runs inside every attempt, on the plugin's side, before the issuer looks at its input.
type defectRuns struct {
	mu     sync.Mutex
	n      map[string]int
	during func()
}

func newDefectRuns() *defectRuns { return &defectRuns{n: make(map[string]int)} }

// take reports how often the issuer ran since the last take.
func (r *defectRuns) take(id string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.n[id]
	r.n[id] = 0
	return n
}

func (r *defectRuns) hook(during func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.during = during
}

func (r *defectRuns) opts() credential.PluginOpts {
	issuer := func(id string, fetch bool) credential.Issuer {
		return credential.Issuer{ID: id, Produces: credential.TypeBearer, Revocation: credential.TTLBound,
			Requires: []credential.Slot{{Name: "parent", Accepts: []string{credential.TypeBearer}}},
			Discover: credential.OneCandidate("only", credential.Metadata{Type: credential.TypeBearer, IdentityLabel: id}),
			Issue: func(ctx context.Context, req credential.IssueRequest) (credential.IssueResult, error) {
				r.mu.Lock()
				r.n[id]++
				during := r.during
				r.mu.Unlock()
				if during != nil {
					during()
				}
				if fetch {
					l, err := req.Input(ctx, "parent")
					if err != nil {
						return nil, err
					}
					l.Wipe()
				}
				return credential.Issued(credential.Bearer([]byte("derived")), credential.Static()), nil
			},
		}
	}
	return credential.PluginOpts{Issuers: []credential.Issuer{issuer("never", false), issuer("fetch", true)}}
}

// twinWorlds is the harness and a twin on the SDK's real adapters whose host hands out whatever lease the
// test sets, with the issuers of defectRuns on both.
type twinWorlds struct {
	harness     *credentialtest.Harness
	twin        *credential.PluginClient
	twinClock   *timeutil.FakeClock
	host        *leaseHost
	harnessRuns *defectRuns
	twinRuns    *defectRuns
}

// mountWorlds mounts both. The harness takes harnessClock, or a clock of its own if that is nil; the twin
// takes twinClock.
func mountWorlds(
	ctx context.Context, t *testing.T, harnessClock, twinClock *timeutil.FakeClock,
) *twinWorlds {
	t.Helper()
	w := &twinWorlds{twinClock: twinClock, host: &leaseHost{}, harnessRuns: newDefectRuns(), twinRuns: newDefectRuns()}
	var options []credentialtest.Option
	if harnessClock != nil {
		options = append(options, credentialtest.WithClock(harnessClock))
	}
	w.harness = credentialtest.Mount(t, "twin", w.harnessRuns.opts(), options...)
	w.twin = twinHost(t, "twin", w.twinRuns.opts(), w.host, twinClock)
	for _, mode := range inputModes() {
		if _, err := w.harness.Discover(ctx, mode); err != nil {
			t.Fatal("the harness could not discover its candidates")
		}
	}
	return w
}

// issue runs one Issue of the issuer on both worlds. The harness is given input; the twin's host hands out
// what it was last set to hand out.
func (w *twinWorlds) issue(ctx context.Context, mode, operation string, input credential.Lease) (error, error) {
	_, harnessErr := w.harness.Issue(ctx, mode, "only", credentialtest.Attempt{
		Inputs: map[string]credential.Lease{"parent": input}})
	result, twinErr := w.twin.Issue(ctx, credential.IssueRequest{IssuerID: mode, CandidateKey: "only",
		OperationID: operation, Silent: true,
		Inputs: []credential.SourceRef{{Slot: "parent", Ref: []byte("twin-source-" + operation)}}})
	if issued, ok := result.(credential.IssuedLease); ok {
		issued.Material.Wipe()
	}
	return harnessErr, twinErr
}

// ranOnce requires that the issuer ran exactly once in each world since the last look.
func (w *twinWorlds) ranOnce(t *testing.T, mode, when string) {
	t.Helper()
	if ran, twinRan := w.harnessRuns.take(mode), w.twinRuns.take(mode); ran != 1 || twinRan != 1 {
		t.Fatalf("%s: the issuer %q ran %d times on the harness and %d on the real adapters, want once on each",
			when, mode, ran, twinRan)
	}
}

// crossExpiry makes every attempt which runs next move its world's clock two hours, past the input's expiry.
func (w *twinWorlds) crossExpiry(on bool) {
	if !on {
		w.harnessRuns.hook(nil)
		w.twinRuns.hook(nil)
		return
	}
	w.harnessRuns.hook(func() { w.harness.Advance(2 * time.Hour) })
	w.twinRuns.hook(func() { w.twinClock.Advance(2 * time.Hour) })
}

// An input whose expiry the clock passes while an earlier attempt is running is still only an input
// which expired: a later attempt which supplies it is dispatched, and the SDK's adapter refuses it when the
// issuer fetches it, exactly as when it expired between attempts. The in-flight attempt itself is the
// harness's own contract: the issued lease is withheld (credential.ErrLeaseExpired), as a host which
// rechecks its grants after an upstream call would; a fetch which came after the expiry is refused by the
// adapter. Each world moves its own frozen clock past the expiry from inside the first attempt.
func TestInputWhichExpiresWhileAnAttemptRunsIsJudgedLikeTheRealAdapter(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	w := mountWorlds(ctx, t, nil, timeutil.NewFakeClock())
	expiring := func(mode string, now time.Time) func() credential.Lease {
		return func() credential.Lease {
			lease := soundInput()
			lease.Handle = []byte("expiring-" + mode)
			lease.Expiry = credential.Until(now.Add(time.Hour))
			return lease
		}
	}
	for _, mode := range inputModes() {
		t.Run(mode, func(t *testing.T) {
			harnessLease := expiring(mode, w.harness.Now())
			w.host.set(expiring(mode, w.twinClock.Now()))

			w.crossExpiry(true)
			inFlight, twinInFlight := w.issue(ctx, mode, "expiring-"+mode+"-1", harnessLease())
			w.crossExpiry(false)
			w.ranOnce(t, mode, "the attempt in flight")
			if mode == "fetch" && class(inFlight) != class(twinInFlight) {
				t.Fatalf("a fetch after the expiry: harness %s, real adapter %s", class(inFlight), class(twinInFlight))
			}
			if mode == "never" && !errors.Is(inFlight, credential.ErrLeaseExpired) {
				t.Fatalf("the lease issued while its input expired was not withheld: %s", class(inFlight))
			}

			later, twinLater := w.issue(ctx, mode, "expiring-"+mode+"-2", harnessLease())
			w.ranOnce(t, mode, "a later attempt with the expired input")
			want := "ok"
			if mode == "fetch" {
				want = codes.Internal.String()
			}
			if class(later) != want || class(twinLater) != want {
				t.Fatalf("a later attempt with the expired input: harness %s, real adapter %s, want both %s",
					class(later), class(twinLater), want)
			}
		})
	}
}
