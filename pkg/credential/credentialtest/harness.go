// Package credentialtest exercises plugin credential providers and consumers without
// installing a host. Mount starts an isolated in-process go-plugin pair with real
// mutually authenticated sockets, negotiation, strict admission and callback binding.
// The scripted host is test support, not a vault, policy engine or production host.
//
// What is real: the broker, mutual TLS, bind proof, raw-frame admission and the
// SDK's delivery checks run unchanged. What is scripted: the host's decisions (which
// leases a slot holds, which inputs an issuer receives, what a prompt answers). The
// harness applies the host prerequisites it can express: a script bound to a consumer slot must be
// valid, and an issuer is only asked to issue for a key Discover returned. What the test supplies to
// an issuer as an input is handed over as given: the SDK's adapter refuses a defective one (a wrong
// type, malformed material, an expired or overlong lease, an undefined revocation class) only when
// the issuer fetches it, so the harness does not refuse it first; an input the test leaves out is simply
// not delivered. It does not implement a production host's grants, storage or policy, so a passing
// test shows a plugin handles the host contract, not that a particular host would authorize it.
//
// The outcome of a cancelled or timed-out Issue, Renew or Resume is unknown, here as behind a real
// host: the issuer may have run, may still be running, or may start after the call returned. A pending
// ticket is therefore spent as soon as its request is handed to the transport, whatever follows, and
// restored only after a refusal the harness made itself before handing anything over. An issuer must
// make a repeated resume of the same pending handle safe, because a real host may deliver one again,
// with a fresh operation ID.
//
// Importing this package mounts nothing and installs no clock, broker or hook. It links
// the same packages as pkg/credential, and so the strict gRPC codec those register
// process-wide: a program that already imports pkg/credential or pkg/sdk is unchanged,
// while one that imports neither gains that codec. Only a mounted pair uses its test clock.
//
// Time moves only through Harness.Advance. The mounted clock is frozen at the wall-clock
// instant of Mount (see WithStartTime and WithClock) and every mounted peer reads it, never
// time.Now. An issuer under test that calls time.Now is therefore judged against a clock
// that does not follow it once Advance moves the harness: after Advance, compute expiry
// from Harness.Now, or pass the issuer the clock given to WithClock.
//
// An external module needs the SDK's gRPC fork replacement, which Go does not
// inherit from this module; see docs/resource-v2-api.md, "Source-session transport".
//
// HashiCorp go-plugin's Serve starts two stdio copyChan readers in newGRPCStdioServer, even in test mode.
// After Retire joins the plugin and its runner, only those readers may remain until Go finalizes the pipe writers.
package credentialtest

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/internal/credentialwire/channel"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/internal/instanceclock"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/internal/testbroker"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
)

const profile = "credentialtest/profile"

// The harness and its scripts may own private state even when there is no active lease.
type redacted struct{}

func (redacted) String() string               { return "[REDACTED]" }
func (redacted) GoString() string             { return "[REDACTED]" }
func (redacted) Format(s fmt.State, _ rune)   { _, _ = io.WriteString(s, "[REDACTED]") }
func (redacted) MarshalJSON() ([]byte, error) { return []byte(`"[REDACTED]"`), nil }
func (redacted) GobEncode() ([]byte, error) {
	return nil, errors.New("protected credential test state")
}

// The operations recorded in Call.Method. Compare against these constants:
// Count and AssertCalls refuse any other name instead of silently matching nothing.
const (
	MethodValidate   = "Validate"
	MethodDescribe   = "Describe"
	MethodImport     = "Import"
	MethodDiscover   = "Discover"
	MethodIssue      = "Issue"
	MethodRenew      = "Renew"
	MethodRevoke     = "Revoke"
	MethodObserve    = "Observe"
	MethodGet        = "Get"
	MethodInvalidate = "Invalidate"
	MethodWatch      = "Watch"
	MethodPrompt     = "Prompt"
	MethodTarget     = "Target"
)

func knownMethod(name string) bool {
	switch name {
	case MethodValidate, MethodDescribe, MethodImport, MethodDiscover, MethodIssue, MethodRenew, MethodRevoke,
		MethodObserve, MethodGet, MethodInvalidate, MethodWatch, MethodPrompt, MethodTarget:
		return true
	default:
		return false
	}
}

// Call describes an operation that reached the mounted plugin or a host callback, never its
// material, references, prompt contents or answer. A plugin operation is recorded when the plugin's
// server admits its frame, before any author code runs, and only then. One the SDK or this harness
// refused before anything left the host (an undeclared issuer or type, an unsupported renewal or
// revocation, an invalid script, a stale receipt, a context which had already ended) is never
// recorded: the history counts what reached the plugin, not attempts. A frame the host stopped waiting
// for (a cancelled or timed-out Issue, Renew or Resume) is recorded whenever the plugin admits it, even
// after that call returned. The issuer may still run for it: the request can reach the plugin, and the
// issuer can start, after the host stopped waiting; if the frame is still parked when the plugin sees
// the cancellation it is refused at native entry and the issuer does not run, and the host cannot tell
// which. The history therefore does not say whether a pending ticket is spent: the ticket is spent once
// its request was handed to the transport, and after a cancellation the outcome is unknown, so wait for
// the issuer's own signal rather than for a count.
// Slot and Issuer are declared names, not opaque IDs or values from a peer failure. The blank first
// field makes a positional literal fail to compile: write the field names, because later releases
// may add fields.
type Call struct {
	_        struct{} // Keeps every literal keyed, so a later field cannot break a test which lists calls.
	Method   string
	Slot     string
	Issuer   string
	Revision uint64
	Prompt   credential.PromptKind
}

// Harness owns one isolated plugin, one profile and one fake host. Do not copy it.
// Issue operations and credential callbacks may run concurrently. Serialize profile
// changes (Bind, Start, Remove) in the test, and do not retire from a mounted callback.
type Harness struct {
	redacted
	t          testing.TB
	owner      string
	clock      *timeutil.FakeClock
	client     *credential.PluginClient
	inventory  credential.Inventory
	handles    bool // The mount negotiated credential.revocation-handle.v1; set once, before the harness is shared.
	provider   providerState
	controller *resourcev2.Controller[func()]
	pair       *testbroker.Pair
	plugin     *credential.Plugin
	stop       func()
	closeOnce  sync.Once
	sequence   atomic.Uint64
	changing   atomic.Bool

	mu       sync.Mutex
	retired  bool
	started  bool
	bound    bool // An attachment may have applied, even if its acknowledgement was lost.
	create   func(context.Context) (func(), error)
	revision uint64
	slots    map[string]*binding
	refs     map[string]*binding
	denied   map[[32]byte]bool
	// What Advance has resolved but not yet announced while it runs; nil otherwise.
	tick *tickState
	// The latest Discover snapshot per issuer: the only keys Issue accepts.
	discovered map[string]map[string]struct{}
	// What each consumer slot's Get and Watch reported as the consumer's target, oldest first, and the
	// target a test pinned for it. Both are guarded by mu and survive Bind.
	reported map[string][][]credential.Claim
	pinned   map[string][]credential.Claim

	eventsMu sync.Mutex
	events   []Call

	// Test barriers. An in-package test sets one to act at a precise point; each is nil otherwise.
	// beforeSend runs after an attempt was registered and before the harness's last check, then its
	// hand-over to the transport. beforePublish runs in Bind after the script was validated and the
	// previous profile ended, before the new references publish. beforeAdmit runs in the plugin's
	// interceptor, on the plugin's goroutine, before an Issue or Renew frame is recorded and handed
	// to the issuer.
	beforeSend    func()
	beforePublish func()
	beforeAdmit   atomic.Pointer[func()]
}

// Mount registers the supplied declarations as one installed plugin. An invalid
// declaration, option, negotiation or bind fails the test. Test cleanup retires both peers.
// Without options the mounted clock starts at the wall-clock instant of the call and then
// moves only through Advance, and the scripted host offers every extension but
// credential.revocation-handle.v1, which no released host offers yet (see WithFeatures).
func Mount(t testing.TB, owner string, opts credential.PluginOpts, options ...Option) *Harness {
	t.Helper()
	var cfg mountConfig
	for _, o := range options {
		if o.apply == nil {
			cfg.fail("credentialtest: the zero Option is invalid")
			break
		}
		o.apply(&cfg)
	}
	if cfg.err != "" {
		t.Fatal(cfg.err)
	}
	clock, started := cfg.frozenClock()
	if !started {
		t.Fatal("credentialtest: the clock could not be started at the requested instant")
	}
	manager, err := credential.NewManager(owner, opts)
	if err != nil {
		t.Fatal(err) // Registration diagnostics name only declaration indices and classes.
	}
	h := &Harness{t: t, owner: owner, clock: clock, plugin: &credential.Plugin{Impl: manager},
		refs: make(map[string]*binding), denied: make(map[[32]byte]bool)}
	defer func() {
		if h.stop == nil {
			h.Retire() // Mount failed; even resources created before the bind need teardown.
		}
	}()
	host := &credential.Plugin{}
	instanceclock.Set(h.plugin, h.clock)
	instanceclock.Set(host, h.clock)
	if len(opts.Slots) != 0 {
		h.mountController()
	}
	log := logging.NewNop()
	// Both channels require the same peer on each side; never share the host
	// leaf or trust root with the plugin. Nothing trusts a process-global CA.
	hostTLS := testbroker.Identity(t, "credentialtest", h.clock)
	pluginTLS := testbroker.Identity(t, "credentialtest", h.clock)
	hostTLS.RootCAs, hostTLS.ClientCAs, pluginTLS.RootCAs, pluginTLS.ClientCAs =
		pluginTLS.RootCAs, pluginTLS.RootCAs, hostTLS.RootCAs, hostTLS.RootCAs
	dial := append(sdk.GRPCDialOptionsWithLogger(log), host.GRPCDialOption())
	h.pair = testbroker.Open(t, testbroker.Config{Name: credential.PluginID, Server: h.plugin, Client: host,
		HostTLS: hostTLS, PluginTLS: pluginTLS, Dial: dial,
		NewServer: func(options []grpc.ServerOption) *grpc.Server {
			options = append(options, grpc.StatsHandler(channel.ConnectionObserver{}),
				grpc.ChainUnaryInterceptor(h.admitted))
			return sdk.GRPCServerFactoryWithLogger(log, options)
		}})
	t.Cleanup(h.Retire)
	dispensed, err := h.pair.RPC.Dispense(credential.PluginID)
	if err != nil {
		t.Fatal("could not dispense the credential test plugin")
	}
	var ok bool
	h.client, ok = dispensed.(*credential.PluginClient)
	if !ok {
		t.Fatal("go-plugin did not dispense a credential client")
	}
	const bindTimeout = 10 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), bindTimeout)
	defer cancel()
	features := []protocol.Feature{protocol.FeatureMaterial, protocol.FeatureTypes, protocol.FeatureIssuers,
		protocol.FeatureSlots, protocol.FeatureHostCallback, protocol.FeaturePrompt}
	features = append(features, cfg.offered()...)
	agreed, err := h.client.Negotiate(ctx, features)
	if err != nil {
		t.Fatal("credential test peers did not negotiate")
	}
	h.handles = slices.Contains(agreed, protocol.FeatureRevocationHandle)
	if h.inventory, err = h.client.Declarations(ctx, owner); err != nil {
		t.Fatal("credential test declarations did not match the installed owner")
	}
	if h.stop, err = h.client.ServeCredentials(ctx, callbacks{h}); err != nil {
		t.Fatal("credential test peers did not finish authenticated binding")
	}
	return h
}

func (h *Harness) mountController() {
	h.t.Helper()
	controller, err := resourcev2.NewController(resourcev2.Config[func()]{
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			return resourcev2.Catalog{}, errors.New("credential test start must not load the resource catalog")
		},
		Lifecycle: &resourcev2.Lifecycle[func()]{
			LoadConnections: func(context.Context) ([]types.Connection, error) { return []types.Connection{{ID: profile}}, nil },
			CreateClient: func(ctx context.Context, _ types.Connection) (*func(), error) {
				h.mu.Lock()
				create := h.create
				h.mu.Unlock()
				if create == nil {
					return nil, errors.New("credential test consumer was not started")
				}
				destroy, createErr := create(ctx)
				return &destroy, createErr
			},
			DestroyClient: func(_ context.Context, destroy *func()) error {
				if *destroy != nil {
					(*destroy)()
				}
				return nil
			},
		},
	})
	if err != nil {
		h.t.Fatal("could not create credential test controller")
	}
	h.controller = controller
	registration := &sdk.Plugin{}
	registration.RegisterCapability(credential.PluginID, h.plugin)
	sdk.RegisterResourcePlugin(registration, controller)
	if _, err = controller.LoadConnections(h.t.Context()); err != nil {
		h.t.Fatal("could not load the credential test profile")
	}
}

// Declarations returns the plugin's declarations as the scripted host received them, under the features
// this mount negotiated: what a host which offered exactly those is told. Presentation (titles, labels,
// help, categories and the rest) is present only if the mount offered credential.presentation.v1, which
// it does unless WithoutFeatures withholds it; a plugin is then described as a host which predates the
// feature sees it. Each call returns an independent copy.
func (h *Harness) Declarations() credential.Inventory {
	h.t.Helper()
	inventory, err := h.client.Declarations(h.t.Context(), h.owner)
	if err != nil {
		h.t.Fatal("credential test declarations could not be read")
	}
	return inventory
}

// Now returns this harness's current simulated time, including in provider callbacks. It
// starts at the wall-clock instant of Mount (or the WithStartTime instant) and moves only
// through Advance. Issuer code under test that reads time.Now instead does not follow it.
func (h *Harness) Now() time.Time {
	// Read the plugin's own per-instance slot, never a second copy, so what a test
	// observes is exactly the time the mounted SDK uses.
	return instanceclock.Get(h.plugin).Now()
}

// Keep identifiers disjoint and unique within a bind, and unguessable across
// simultaneous slots and issuer attempts. Tests compare identities, not bytes.
func (h *Harness) fresh(prefix string) string {
	return prefix + strconv.FormatUint(h.sequence.Add(1), 10) + "-" + rand.Text()
}

func (h *Harness) record(call Call) {
	h.eventsMu.Lock()
	h.events = append(h.events, call)
	h.eventsMu.Unlock()
}

// Calls returns an independent snapshot in observation order. Concurrent operations
// need not arrive in any particular order; use Count when ordering is not a contract.
func (h *Harness) Calls() []Call {
	h.eventsMu.Lock()
	defer h.eventsMu.Unlock()
	return slices.Clone(h.events)
}

// Count counts exact matches, including zero-valued fields. A Method that is not one of the
// Method constants fails the test, whatever else it names, instead of silently counting nothing.
func (h *Harness) Count(want Call) int {
	h.t.Helper()
	if !knownMethod(want.Method) {
		h.t.Errorf("credential Count names an unknown call method (use the Method constants; values redacted)")
		return 0
	}
	h.eventsMu.Lock()
	defer h.eventsMu.Unlock()
	n := 0
	for _, call := range h.events {
		if call == want {
			n++
		}
	}
	return n
}

// AssertCalls checks the complete ordered history. Failure reports counts and the
// first mismatch index, never either event: even mistaken expectations may be secret.
// An expectation whose Method is not one of the Method constants fails at its index.
func (h *Harness) AssertCalls(want ...Call) {
	h.t.Helper()
	for i, call := range want {
		if !knownMethod(call.Method) {
			h.t.Errorf("credential call expectation at index %d names an unknown method (values redacted)", i)
			return
		}
	}
	got := h.Calls()
	for i := range min(len(got), len(want)) {
		if got[i] != want[i] {
			h.t.Errorf("credential call mismatch at index %d (values redacted)", i)
			return
		}
	}
	if len(got) != len(want) {
		h.t.Errorf("credential call count: got %d, want %d", len(got), len(want))
	}
}

// Retire permanently revokes all references, stops the authenticated bind, and
// joins the in-process plugin. It is idempotent. No test clock tick is necessary.
func (h *Harness) Retire() {
	h.closeOnce.Do(func() {
		h.mu.Lock()
		h.retired = true
		for ref, b := range h.refs {
			h.dropLocked(ref, b, bindLost())
		}
		h.slots, h.denied, h.create = nil, nil, nil
		h.mu.Unlock()
		if h.stop != nil {
			h.stop()
		}
		_ = h.plugin.Close()
		if h.controller != nil {
			if err := h.controller.Close(); err != nil {
				h.t.Error("credential test consumer teardown failed")
			}
		}
		if h.pair != nil {
			h.pair.Close()
		}
		h.retireProvider()
	})
}
