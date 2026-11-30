package credentialtest_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/internal/credentialwire/channel"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/credential"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/credentialtest"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/internal/testbroker"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
)

// A host with no source to offer. The issuer under test needs no callback.
type bareHost struct{}

var errNoSource = errors.New("this host holds no sources")

func (bareHost) Get(context.Context, []byte) (credential.Lease, error) {
	return credential.Lease{}, errNoSource
}

func (bareHost) Invalidate(context.Context, []byte, []byte, uint64, credential.RejectionReason) error {
	return errNoSource
}

func (bareHost) Watch(context.Context, []byte) (credential.Replacement, credential.ReplacementStream, error) {
	return credential.Replacement{}, nil, errNoSource
}

func (bareHost) Prompt(context.Context, string, credential.Prompt) (credential.PromptDisposition, error) {
	return credential.PromptPresented, nil
}

// realClockHost is the same SDK transports, broker, mutual TLS, observers and
// admission that Mount builds, with NO clock override on either peer: the path
// a production host takes. It exists only so the harness can be compared with it.
func realClockHost(t *testing.T, owner string, opts credential.PluginOpts) *credential.PluginClient {
	t.Helper()
	manager, err := credential.NewManager(owner, opts)
	if err != nil {
		t.Fatal("could not register the twin plugin")
	}
	server, host := &credential.Plugin{Impl: manager}, &credential.Plugin{}
	log := logging.NewNop()
	clock := timeutil.RealClock{}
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
	stop, err := client.ServeCredentials(ctx, bareHost{})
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
	twin := realClockHost(t, "twin", opts)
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
	twin := realClockHost(t, "twin", opts)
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
