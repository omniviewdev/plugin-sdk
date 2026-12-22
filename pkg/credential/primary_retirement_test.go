package credential //nolint:testpackage // Isolate the raw server and the typed receiver's last delivery boundary.

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

func TestPrimaryServerWithholdsInFlightIssuerOutcome(t *testing.T) {
	for _, event := range []string{"host-stop", "raw-negotiation-refused", "plugin-close"} {
		t.Run(event, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			opts := testOpts(clock)
			entered, release := make(chan context.Context, 1), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			wait := workerSignals(t)
			original := testMaterial()
			native := func(ctx context.Context) (IssueResult, error) {
				entered <- ctx
				if err := wait(release, "native issuer release"); err != nil {
					return nil, err
				}
				switch event {
				case "host-stop":
					return Issued(original, Static()), nil
				case "raw-negotiation-refused":
					return Pending{Handle: original["token"], RetryAfter: time.Second}, nil
				default:
					return nil, ErrAccessRequired
				}
			}
			opts.Issuers[0].Issue = func(ctx context.Context, _ IssueRequest) (IssueResult, error) { return native(ctx) }
			opts.Issuers[0].Renew = func(ctx context.Context, _ LeaseOperation) (IssueResult, error) { return native(ctx) }
			f := newBrokerFixture(t, clock, opts)
			handshake(t, f.client)
			stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
			require.NoError(t, err)
			defer stop()
			type response struct {
				result  *pb.IssueResult
				err     error
				trailer metadata.MD
			}
			done := make(chan response, 1)
			go func() {
				var r response
				if event == "raw-negotiation-refused" {
					r.result, r.err = f.wire.Renew(t.Context(), toOperation(testOperation()), grpc.Trailer(&r.trailer))
				} else {
					req := &pb.IssueRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer,
						CandidateKey: "candidate", OperationId: "retire"}
					r.result, r.err = f.wire.Issue(t.Context(), req, grpc.Trailer(&r.trailer))
				}
				done <- r
			}()
			ctx := awaitValue(t, entered, "protected native issuer entry")
			switch event {
			case "host-stop":
				stop()
			case "raw-negotiation-refused":
				req := &pb.Features{Version: contract.CredentialWire, Features: []string{string(protocol.FeatureMaterial)}}
				_, err = f.wire.Negotiate(t.Context(), req)
				require.Equal(t, codes.FailedPrecondition, status.Code(err))
			default:
				require.NoError(t, (&Plugin{Impl: f.manager}).Close())
			}
			awaitSignal(t, ctx.Done(), "pair retirement reaching native issuer")
			unblock()
			r := awaitValue(t, done, "raw protected reply after retirement")
			require.Nil(t, r.result)
			wantFailure{code: codes.Unauthenticated}.wire(t, r.err, r.trailer)
			require.Equal(t, []byte(canary), original["token"], "stale output may not wipe author-owned bytes")
		})
	}
}

type pausedIssuerReceipt struct {
	pb.CredentialPluginClient
	received chan<- primaryReceipt
	release  <-chan struct{}
	wait     workerWait
}
type primaryReceipt struct {
	out *pb.IssueResult
	err error
}

func (p pausedIssuerReceipt) Issue(
	ctx context.Context, r *pb.IssueRequest, opts ...grpc.CallOption,
) (*pb.IssueResult, error) {
	out, err := p.CredentialPluginClient.Issue(ctx, r, opts...)
	p.received <- primaryReceipt{out, err}
	if waitErr := p.wait(p.release, "typed primary delivery release"); waitErr != nil {
		return nil, waitErr
	}
	return out, err
}

func TestPrimaryClientWithholdsAlreadyAdmittedIssuerOutcome(t *testing.T) {
	for _, outcome := range []string{"issued", "pending", "actionable"} {
		t.Run(outcome, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			opts := testOpts(clock)
			nativeData := testMaterial()
			opts.Issuers[0].Issue = func(context.Context, IssueRequest) (IssueResult, error) {
				switch outcome {
				case "issued":
					return Issued(nativeData, Static()), nil
				case "pending":
					return Pending{Handle: nativeData["token"], RetryAfter: time.Second}, nil
				default:
					return nil, ErrAccessRequired
				}
			}
			f := newBrokerFixture(t, clock, opts)
			handshake(t, f.client)
			stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
			require.NoError(t, err)
			defer stop()
			received, release := make(chan primaryReceipt, 1), make(chan struct{})
			unblock := sync.OnceFunc(func() { close(release) })
			defer unblock()
			f.client.rpc = pausedIssuerReceipt{f.client.rpc, received, release, workerSignals(t)}
			type result struct {
				value IssueResult
				err   error
			}
			returned := make(chan result, 1)
			go func() {
				r := testIssue()
				r.MaxTTL = 0
				v, e := f.client.Issue(t.Context(), r)
				returned <- result{v, e}
			}()
			r := awaitValue(t, received, "already admitted real issuer reply")
			var private []byte
			switch outcome {
			case "issued":
				require.NoError(t, r.err)
				private = r.out.GetIssued().GetMaterial().GetFields()["token"]
			case "pending":
				require.NoError(t, r.err)
				private = r.out.GetPending().GetHandle()
			default:
				require.ErrorIs(t, r.err, ErrAccessRequired)
			}
			if outcome != "actionable" {
				require.Equal(t, []byte(canary), private)
			}
			stop()
			unblock()
			late := awaitValue(t, returned, "typed withheld outcome")
			require.Nil(t, late.value)
			wantFailure{code: codes.Unauthenticated}.host(t, late.err)
			require.True(t, bytes.Equal(private, make([]byte, len(private))), "receiver-owned protected bytes were not cleared")
			require.Equal(t, []byte(canary), nativeData["token"])
		})
	}
}

func TestRawPrimaryReplyCannotOutliveBindDuringTelemetry(t *testing.T) {
	clock := timeutil.NewFakeClock()
	opts := testOpts(clock)
	original := testMaterial()
	opts.Issuers[0].Issue = func(context.Context, IssueRequest) (IssueResult, error) {
		return Issued(original, Static()), nil
	}
	f := newBrokerFixture(t, clock, opts)
	handshake(t, f.client)
	stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
	require.NoError(t, err)
	defer stop()
	g := f.manager.callbackClient().generation
	ended := make(chan struct{})
	onCredentialSpanEnd(t, trace.SpanKindServer, pb.CredentialPlugin_Issue_FullMethodName, func() {
		g.retire()
		close(ended)
	})
	var trailer metadata.MD
	r, err := f.wire.Issue(t.Context(), &pb.IssueRequest{Version: contract.CredentialWire, IssuerId: fixtureIssuer,
		OperationId: "retire", CandidateKey: "candidate"}, grpc.Trailer(&trailer))
	awaitSignal(t, ended, "bind retired after native successful result")
	require.Nil(t, r)
	wantFailure{code: codes.Unauthenticated}.wire(t, err, trailer)
	require.Equal(t, []byte(canary), original["token"])
}

func TestPrimaryClientFencesProtectedResultsAfterSpanExport(t *testing.T) {
	for _, tc := range []struct {
		method string
		call   func(context.Context, *PluginClient) (any, error)
	}{
		{pb.CredentialPlugin_Validate_FullMethodName, func(ctx context.Context, p *PluginClient) (any, error) {
			return nil, p.Validate(ctx, fixtureType, testMaterial())
		}},
		{pb.CredentialPlugin_Describe_FullMethodName, func(ctx context.Context, p *PluginClient) (any, error) {
			return p.Describe(ctx, fixtureType, testMaterial())
		}},
		{pb.CredentialPlugin_Import_FullMethodName, func(ctx context.Context, p *PluginClient) (any, error) {
			return p.Import(ctx, ImportRequest{Type: fixtureType, Document: []byte(canary)})
		}},
		{pb.CredentialPlugin_Revoke_FullMethodName, func(ctx context.Context, p *PluginClient) (any, error) {
			return p.Revoke(ctx, testOperation())
		}},
		{pb.CredentialPlugin_Observe_FullMethodName, func(ctx context.Context, p *PluginClient) (any, error) {
			return p.Observe(ctx, testOperation())
		}},
	} {
		t.Run(strings.TrimPrefix(tc.method, "/"+credentialService), func(t *testing.T) {
			type response struct {
				out any
				err error
			}
			wire := make(chan response, 1)
			capture := func(ctx context.Context, method string, in, out any, conn *grpc.ClientConn,
				next grpc.UnaryInvoker, opts ...grpc.CallOption,
			) error {
				err := next(ctx, method, in, out, conn, opts...)
				if method == tc.method {
					wire <- response{out, err} // Retain the real receiver's buffer, not a copy.
				}
				return err
			}
			clock := timeutil.NewFakeClock()
			f := configuredBrokerFixture(t, clock, testOpts(clock), brokerConfig{dialOptions: func(p *Plugin) []grpc.DialOption {
				return []grpc.DialOption{p.GRPCDialOption(), grpc.WithChainUnaryInterceptor(capture)}
			}})
			handshake(t, f.client)
			stop, err := f.client.ServeCredentials(t.Context(), rejectCallbacks{})
			require.NoError(t, err)
			defer stop()
			exporting, resume := holdCredentialReceipt(t, tc.method)
			defer resume()
			returned := make(chan response, 1)
			go func() {
				v, callErr := tc.call(t.Context(), f.client)
				returned <- response{v, callErr}
			}()
			awaitSignal(t, exporting, "client exporting its completed RPC")
			received := awaitValue(t, wire, "successful real plugin reply")
			require.NoError(t, received.err)
			version, ok := received.out.(interface{ GetVersion() uint32 })
			require.True(t, ok)
			require.Equal(t, contract.CredentialWire, version.GetVersion())
			var token []byte
			if tc.method == pb.CredentialPlugin_Import_FullMethodName {
				drafts, isDraft := received.out.(*pb.ImportDrafts)
				require.True(t, isDraft)
				require.Len(t, drafts.GetCredentials(), 1)
				token = drafts.GetCredentials()[0].GetMaterial().GetFields()["token"]
				require.Equal(t, []byte(canary), token)
			}
			stop()
			resume()
			result := awaitValue(t, returned, "typed result after bind retirement")
			wantFailure{code: codes.Unauthenticated}.host(t, result.err)
			require.Zero(t, result.out)
			if token != nil {
				require.Equal(t, make([]byte, len(token)), token, "wipe the decoded draft's backing bytes")
			}
		})
	}
}
