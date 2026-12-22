package credential //nolint:testpackage // Drives the private transport against independent wire peers.

import (
	"bytes"
	"context"
	"slices"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// A lease of the test issuer names itself twice, and the two names are never the same value: the renewal
// state (canary) is what Renew needs and may hold the credential itself, and the revocation handle
// (handleCanary) is all Revoke needs and holds none of it. A test which reads what Revoke received can
// therefore tell the two apart.
func revocableLease(clock timeutil.Clock) IssuedLease {
	lease := Issued(testMaterial(), Until(clock.Now().Add(time.Minute)))
	lease.IssuerPrivateState, lease.Renewable = []byte(canary), true
	lease.RevocationHandle = []byte(handleCanary)
	return lease
}

// namedLease is how a call named its lease to the issuer: by its private state, by its revocation handle,
// or by neither. A copy, since the SDK lends the callback what it received.
type namedLease struct{ state, handle []byte }

// issuedLease is the lease an Issue or Renew result holds.
func issuedLease(t *testing.T, result IssueResult) IssuedLease {
	t.Helper()
	lease, ok := result.(IssuedLease)
	require.True(t, ok, "the result is not an issued lease")
	return lease
}

// revocationOpts is the test issuer with Issue and Renew returning what lease makes, and Revoke and Observe
// reporting how they were told which lease to end or inspect.
func revocationOpts(clock timeutil.Clock, lease func() IssuedLease, seen chan<- namedLease) PluginOpts {
	opts := testOpts(clock)
	issuer := &opts.Issuers[0]
	issuer.Issue = func(context.Context, IssueRequest) (IssueResult, error) { return lease(), nil }
	issuer.Renew = func(context.Context, LeaseOperation) (IssueResult, error) { return lease(), nil }
	record := func(_ context.Context, op LeaseOperation) (Observation, error) {
		seen <- namedLease{bytes.Clone(op.IssuerPrivateState), bytes.Clone(op.RevocationHandle)}
		return Observation{Outcome: ObservationRevoked, ObservedAt: clock.Now()}, nil
	}
	issuer.Revoke, issuer.Observe = record, record
	return opts
}

// withHandle is the test lease as a host which holds a revocation handle names it: by the handle alone.
func withHandle(handle []byte) LeaseOperation {
	op := testOperation()
	op.IssuerPrivateState, op.RevocationHandle = nil, handle
	return op
}

// Toward a host which did not negotiate credential.revocation-handle.v1 the SDK omits the handle, whatever the
// issuer returned. Toward one which did, it delivers the handle beside the renewal state, never in its place.
func TestRevocationHandleCrossesOnlyWhenNegotiated(t *testing.T) {
	for _, tc := range []struct {
		name  string
		offer []protocol.Feature
		want  []byte
	}{
		{"old host", testRoles(), nil},
		{"current host", currentOffer(), []byte(handleCanary)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			f, agreed := boundExtended(t, clock, revocationOpts(clock, func() IssuedLease { return revocableLease(clock) },
				make(chan namedLease, 1)), tc.offer, fixtureConfig{}, rejectCallbacks{})
			require.Equal(t, tc.want != nil, slices.Contains(agreed, protocol.FeatureRevocationHandle))
			ctx := t.Context()

			issued, err := f.client.Issue(ctx, testIssue())
			require.NoError(t, err)
			renewed, err := f.client.Renew(ctx, testOperation())
			require.NoError(t, err)
			for _, lease := range []IssuedLease{issuedLease(t, issued), issuedLease(t, renewed)} {
				require.Equal(t, tc.want, lease.RevocationHandle)
				require.Equal(t, []byte(canary), lease.IssuerPrivateState, "the renewal state still reaches the host")
				require.NotEqual(t, lease.IssuerPrivateState, lease.RevocationHandle)
			}

			// The frames themselves, as another implementation of the host would read them.
			reply, err := f.wire.Issue(ctx, rawIssue(testIssue()))
			require.NoError(t, err)
			require.Equal(t, tc.want, reply.GetIssued().GetRevocationHandle())
			reply, err = f.wire.Renew(ctx, toOperation(testOperation()))
			require.NoError(t, err)
			require.Equal(t, tc.want, reply.GetIssued().GetRevocationHandle())
		})
	}
}

// The test issuer never hands back its renewal state as its handle, nor any part of the material in it, so
// the assertions about which of the two a call carried mean something.
func TestTheTestIssuerNeverNamesItsLeaseByItsRenewalState(t *testing.T) {
	clock := timeutil.NewFakeClock()
	f, _ := boundExtended(t, clock, testOpts(clock), currentOffer(), fixtureConfig{}, rejectCallbacks{})
	out, err := f.client.Issue(t.Context(), testIssue())
	require.NoError(t, err)
	lease := issuedLease(t, out)
	require.NotEmpty(t, lease.RevocationHandle)
	require.NotEmpty(t, lease.IssuerPrivateState)
	require.NotEqual(t, lease.IssuerPrivateState, lease.RevocationHandle)
	require.False(t, bytes.Contains(lease.RevocationHandle, lease.IssuerPrivateState))
	for _, value := range lease.Material {
		require.False(t, bytes.Contains(lease.RevocationHandle, value), "the handle holds the credential")
	}
}

// What a call carries of its lease is exactly one of two things: before the agreement the issuer's private
// state, after it the revocation handle and no state. Either side refuses the other shape, and the issuer
// never runs for it. Renew is never named by a handle.
//
//nolint:gocognit // A table of cases, each run against both hosts.
func TestRevokeAndObserveNameTheLeaseByTheAgreement(t *testing.T) {
	atLimit := bytes.Repeat([]byte("h"), cw.MaxRevocationHandleBytes)
	overLimit := bytes.Repeat([]byte("h"), cw.MaxRevocationHandleBytes+1)
	for _, tc := range []struct {
		name    string
		offer   []protocol.Feature
		current bool
	}{
		{"old host", testRoles(), false},
		{"current host", currentOffer(), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			seen := make(chan namedLease, 8)
			tap := &clientTap{}
			f, agreed := boundBroker(t, clock, revocationOpts(clock, func() IssuedLease { return revocableLease(clock) }, seen),
				tc.offer, brokerConfig{dialOptions: tap.options}, rejectCallbacks{})
			require.Equal(t, tc.current, slices.Contains(agreed, protocol.FeatureRevocationHandle))
			ctx := t.Context()

			both := withHandle([]byte(handleCanary))
			both.IssuerPrivateState = []byte(canary)
			neither := testOperation()
			neither.IssuerPrivateState = nil
			// Each shape and whether it is a call this peer pair admits.
			shapes := []struct {
				name string
				op   LeaseOperation
				ok   bool
			}{
				{"the private state", testOperation(), !tc.current},
				{"the handle", withHandle([]byte(handleCanary)), tc.current},
				{"the handle at its limit", withHandle(atLimit), tc.current},
				{"a handle over its limit", withHandle(overLimit), false},
				{"both", both, false},
				{"neither", neither, !tc.current},
			}
			for _, call := range []struct {
				name, method string
				client       func(context.Context, LeaseOperation) (Observation, error)
				raw          func(context.Context, *pb.LeaseOperation, ...grpc.CallOption) (*pb.Observation, error)
			}{
				{"revoke", pb.CredentialPlugin_Revoke_FullMethodName, f.client.Revoke, f.wire.Revoke},
				{"observe", pb.CredentialPlugin_Observe_FullMethodName, f.client.Observe, f.wire.Observe},
			} {
				for _, shape := range shapes {
					t.Run(call.name+"/"+shape.name, func(t *testing.T) {
						sent := len(tap.sent(call.method))
						_, err := call.client(ctx, shape.op)
						if !shape.ok {
							require.Equal(t, codes.InvalidArgument, status.Code(err))
							require.Len(t, tap.sent(call.method), sent, "the host sent a frame its plugin would refuse")
						} else {
							require.NoError(t, err)
							named := awaitValue(t, seen, "issuer run")
							if len(shape.op.RevocationHandle) != 0 {
								require.Equal(t, shape.op.RevocationHandle, named.handle)
								require.Empty(t, named.state, "the issuer was sent state as well as the handle")
							} else {
								require.Equal(t, string(shape.op.IssuerPrivateState), string(named.state))
								require.Empty(t, named.handle)
							}
						}
						// A sender which skips the client is refused by the plugin in the same way.
						_, err = call.raw(ctx, toOperation(shape.op))
						if !shape.ok {
							require.Equal(t, codes.InvalidArgument, status.Code(err))
							require.Empty(t, seen, "a refused call reached the issuer")
							return
						}
						require.NoError(t, err)
						awaitValue(t, seen, "issuer run")
					})
				}
			}

			// A lease is renewed by its state in every agreement, and the handle is no part of it. The host's
			// own client refuses a Renew which carries one before any frame leaves it.
			renewMethod := pb.CredentialPlugin_Renew_FullMethodName
			renew := testOperation()
			_, err := f.client.Renew(ctx, renew)
			require.NoError(t, err)
			require.Len(t, tap.sent(renewMethod), 1)
			renew.RevocationHandle = []byte(handleCanary)
			_, err = f.client.Renew(ctx, renew)
			require.Equal(t, codes.InvalidArgument, status.Code(err))
			require.Len(t, tap.sent(renewMethod), 1, "the host sent a Renew which carried a handle")
			_, err = f.wire.Renew(ctx, toOperation(renew))
			require.Equal(t, codes.InvalidArgument, status.Code(err))
		})
	}
}

// An issuer which declares no revocation has no handle to be named by, in any agreement, and an issuer
// whose class is ttl-bound declares none even when it implements Revoke or Observe.
func TestAnIssuerWhichDeclaresNoRevocationIsNamedByItsState(t *testing.T) {
	for _, tc := range []struct {
		name            string
		revoke, observe bool
	}{
		{"neither callback", false, false},
		{"a Revoke callback", true, false},
		{"an Observe callback", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			seen := make(chan namedLease, 4)
			opts := revocationOpts(clock, func() IssuedLease {
				lease := revocableLease(clock)
				lease.RevocationHandle = nil
				return lease
			}, seen)
			issuer := &opts.Issuers[0]
			issuer.Revocation = TTLBound
			if !tc.revoke {
				issuer.Revoke = nil
			}
			if !tc.observe {
				issuer.Observe = nil
			}
			f, agreed := boundExtended(t, clock, opts, currentOffer(), fixtureConfig{}, rejectCallbacks{})
			require.Contains(t, agreed, protocol.FeatureRevocationHandle)
			ctx := t.Context()

			_, err := f.client.Issue(ctx, testIssue())
			require.NoError(t, err, "a ttl-bound issuer needs no handle")
			for _, call := range []struct {
				name   string
				has    bool
				client func(context.Context, LeaseOperation) (Observation, error)
			}{{"revoke", tc.revoke, f.client.Revoke}, {"observe", tc.observe, f.client.Observe}} {
				if !call.has {
					_, err = call.client(ctx, testOperation())
					require.Equal(t, codes.Unimplemented, status.Code(err), call.name)
					continue
				}
				_, err = call.client(ctx, testOperation())
				require.NoError(t, err, call.name)
				named := awaitValue(t, seen, call.name)
				require.Equal(t, []byte(canary), named.state, call.name)
				require.Empty(t, named.handle, call.name)
				_, err = call.client(ctx, withHandle([]byte(handleCanary)))
				require.Equal(t, codes.InvalidArgument, status.Code(err), call.name)
			}
		})
	}
}

// An issuer which declares revocation must say how each lease it issues or renews is revoked, once the host
// negotiated it: a handle of 1 to 512 bytes, or that the lease is unrevocable, and never neither or both. One
// which does not must say nothing. Anything else is a lease the SDK refuses to deliver, which the host sees as
// DataLoss, whichever way it asks. A host which did not negotiate it is sent neither and is delivered the lease
// whatever the issuer returned.
//
//nolint:gocognit // A table of cases, each run against both hosts.
func TestTheRevocationHandleOfALeaseIsHeldToTheAgreement(t *testing.T) {
	for _, kind := range []struct {
		name     string
		class    RevocationClass
		declares bool
	}{
		{"verified", Verified, true},
		{"explicit", Explicit, true},
		{"ttl-bound", TTLBound, false},
	} {
		for _, statement := range []struct {
			name        string
			handle      []byte
			unrevocable bool
			// whether the peers admit it from an issuer which declares revocation, and from one which does not
			declares, undeclared bool
		}{
			{"none", nil, false, false, true},
			{"one byte", []byte("h"), false, true, false},
			{"the limit", bytes.Repeat([]byte("h"), cw.MaxRevocationHandleBytes), false, true, false},
			{"over the limit", bytes.Repeat([]byte("h"), cw.MaxRevocationHandleBytes+1), false, false, false},
			{"unrevocable", nil, true, true, false},
			{"unrevocable beside a handle", []byte("h"), true, false, false},
		} {
			for _, negotiated := range []bool{false, true} {
				offer, name := testRoles(), "not negotiated"
				if negotiated {
					offer, name = currentOffer(), "negotiated"
				}
				t.Run(kind.name+"/"+statement.name+"/"+name, func(t *testing.T) {
					clock := timeutil.NewFakeClock()
					opts := revocationOpts(clock, func() IssuedLease {
						lease := revocableLease(clock)
						lease.RevocationHandle, lease.Unrevocable = statement.handle, statement.unrevocable
						return lease
					}, make(chan namedLease, 1))
					opts.Issuers[0].Revocation = kind.class
					if !kind.declares {
						opts.Issuers[0].Revoke, opts.Issuers[0].Observe = nil, nil
					} else if kind.class == Explicit {
						opts.Issuers[0].Observe = nil
					}
					f, _ := boundExtended(t, clock, opts, offer, fixtureConfig{}, rejectCallbacks{})
					ctx := t.Context()

					want := codes.OK
					switch {
					case !negotiated:
					case kind.declares && !statement.declares, !kind.declares && !statement.undeclared:
						want = codes.DataLoss
					}
					_, issueErr := f.client.Issue(ctx, testIssue())
					_, renewErr := f.client.Renew(ctx, testOperation())
					_, rawIssueErr := f.wire.Issue(ctx, rawIssue(testIssue()))
					rawRenewed, rawRenewErr := f.wire.Renew(ctx, toOperation(testOperation()))
					for _, err := range []error{issueErr, renewErr, rawIssueErr, rawRenewErr} {
						require.Equal(t, want, status.Code(err))
					}
					if want != codes.OK {
						return
					}
					frame := rawRenewed.GetIssued()
					if negotiated {
						require.Equal(t, statement.unrevocable, frame.GetUnrevocable())
						return
					}
					require.Empty(t, frame.GetRevocationHandle(), "the frame carried a handle nobody negotiated")
					require.False(t, frame.GetUnrevocable(), "the frame carried a statement nobody negotiated")
				})
			}
		}
	}
}

// A plugin which ignores the agreement is refused by the host, as one which names an audience nobody
// negotiated is: it cannot read a handle it did not negotiate, and has nothing to revoke by without one.
func TestHostRefusesALeaseWhoseHandleBreaksTheAgreement(t *testing.T) {
	set := func(handle []byte, unrevocable bool) func(*pb.Issued) {
		return func(i *pb.Issued) { i.RevocationHandle, i.Unrevocable = handle, unrevocable }
	}
	holdsSecret := func(i *pb.Issued) {
		i.RevocationHandle = append([]byte("lease-"), i.GetMaterial().GetFields()["token"]...)
	}
	limit := bytes.Repeat([]byte("h"), cw.MaxRevocationHandleBytes)
	for _, tc := range []struct {
		name   string
		offer  []protocol.Feature
		tamper func(*pb.Issued)
		code   codes.Code
		want   []byte
		marked bool // The lease is delivered stated unrevocable.
	}{
		{"old host, a handle", testRoles(), set([]byte(handleCanary), false), codes.DataLoss, nil, false},
		{"old host, none", testRoles(), set(nil, false), codes.OK, nil, false},
		{"old host, the unrevocable statement", testRoles(), set(nil, true), codes.DataLoss, nil, false},
		{"current host, none", currentOffer(), set(nil, false), codes.DataLoss, nil, false},
		{"current host, a handle", currentOffer(), set([]byte(handleCanary), false), codes.OK, []byte(handleCanary), false},
		{"current host, the limit", currentOffer(), set(limit, false), codes.OK, limit, false},
		{"current host, over the limit", currentOffer(), set(append(slices.Clone(limit), 'h'), false),
			codes.DataLoss, nil, false},
		{"current host, the unrevocable statement", currentOffer(), set(nil, true), codes.OK, nil, true},
		{"current host, the statement beside a handle", currentOffer(), set([]byte(handleCanary), true),
			codes.DataLoss, nil, false},
		{"current host, a handle which holds the lease's secret", currentOffer(), holdsSecret, codes.DataLoss, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			opts := testOpts(clock)
			peer := uncheckedPeer(t, clock, opts)
			intercept := func(ctx context.Context, in any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
				out, err := next(ctx, in)
				if reply, ok := out.(*pb.IssueResult); ok && err == nil && reply.GetIssued() != nil {
					tc.tamper(reply.GetIssued())
				}
				return out, err
			}
			f, _ := boundExtended(t, clock, opts, tc.offer, fixtureConfig{foreign: peer, interceptor: intercept},
				rejectCallbacks{})
			ctx := t.Context()
			out, err := f.client.Issue(ctx, testIssue())
			require.Equal(t, tc.code, status.Code(err))
			if err == nil {
				require.Equal(t, tc.want, issuedLease(t, out).RevocationHandle)
				require.Equal(t, tc.marked, issuedLease(t, out).Unrevocable)
			}
			_, err = f.client.Renew(ctx, testOperation())
			require.Equal(t, tc.code, status.Code(err))
		})
	}
}

// A plugin's own middleware can change the reply after the native handler returned, or answer without it.
// What it answers is held to the agreement as the lease the issuer returned was.
func TestPluginRefusesAnInterceptedLeaseBeyondTheRevocationAgreement(t *testing.T) {
	for _, tc := range []struct {
		name  string
		offer []protocol.Feature
		set   func(*pb.Issued)
		code  codes.Code
	}{
		{"old host, a handle added", testRoles(), func(i *pb.Issued) { i.RevocationHandle = []byte(handleCanary) },
			codes.DataLoss},
		{"old host, untouched", testRoles(), func(*pb.Issued) {}, codes.OK},
		{"current host, the handle removed", currentOffer(), func(i *pb.Issued) { i.RevocationHandle = nil },
			codes.DataLoss},
		{"current host, a handle over the limit", currentOffer(),
			func(i *pb.Issued) { i.RevocationHandle = bytes.Repeat([]byte("h"), cw.MaxRevocationHandleBytes+1) },
			codes.DataLoss},
		{"current host, untouched", currentOffer(), func(*pb.Issued) {}, codes.OK},
		{"old host, the unrevocable statement added", testRoles(), func(i *pb.Issued) { i.Unrevocable = true },
			codes.DataLoss},
		{"current host, the statement beside the handle", currentOffer(), func(i *pb.Issued) { i.Unrevocable = true },
			codes.DataLoss},
		{"current host, the statement in place of the handle", currentOffer(),
			func(i *pb.Issued) { i.RevocationHandle, i.Unrevocable = nil, true }, codes.OK},
		{"current host, a handle which holds the lease's secret", currentOffer(), func(i *pb.Issued) {
			i.RevocationHandle = append([]byte("lease-"), i.GetMaterial().GetFields()["token"]...)
		}, codes.DataLoss},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			intercept := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
				out, err := next(ctx, in)
				if reply, ok := out.(*pb.IssueResult); ok && err == nil && reply.GetIssued() != nil &&
					info.FullMethod == pb.CredentialPlugin_Issue_FullMethodName {
					tc.set(reply.GetIssued())
				}
				return out, err
			}
			f, _ := boundExtended(t, clock, testOpts(clock), tc.offer, fixtureConfig{interceptor: intercept},
				rejectCallbacks{})
			_, err := f.wire.Issue(t.Context(), rawIssue(testIssue()))
			require.Equal(t, tc.code, status.Code(err))
		})
	}
}

// A request frame the middleware answers for, without the native handler, is held to the same rule: a call
// which names its lease the wrong way is not one the plugin would have run.
func TestPluginRefusesAnInterceptedRevokeWhichNamesItsLeaseTheWrongWay(t *testing.T) {
	answer := func(ctx context.Context, in any, info *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		if info.FullMethod == pb.CredentialPlugin_Revoke_FullMethodName {
			return &pb.Observation{Version: contract.CredentialWire, Outcome: string(ObservationRevoked),
				ObservedAt: timestamppb.New(time.Unix(1, 0))}, nil // Not the issuer.
		}
		return next(ctx, in)
	}
	for _, tc := range []struct {
		name  string
		offer []protocol.Feature
		op    LeaseOperation
		code  codes.Code
	}{
		{"old host, the state", testRoles(), testOperation(), codes.OK},
		{"current host, the handle", currentOffer(), withHandle([]byte(handleCanary)), codes.OK},
		{"current host, the state", currentOffer(), testOperation(), codes.DataLoss}, // Not a call the plugin would run.
	} {
		t.Run(tc.name, func(t *testing.T) {
			clock := timeutil.NewFakeClock()
			f, _ := boundExtended(t, clock, testOpts(clock), tc.offer, fixtureConfig{interceptor: answer},
				rejectCallbacks{})
			_, err := f.wire.Revoke(t.Context(), toOperation(tc.op))
			require.Equal(t, tc.code, status.Code(err))
		})
	}
}

// The agreement table: which frame names a lease, for which issuer.
func TestAdmitsLeaseAddress(t *testing.T) {
	handle, state := []byte(handleCanary), []byte(canary)
	long := bytes.Repeat([]byte("h"), cw.MaxRevocationHandleBytes+1)
	for _, tc := range []struct {
		name   string
		class  string
		agreed bool
		frame  *pb.LeaseOperation
		want   bool
	}{
		{"state before the agreement", cw.Verified, false, &pb.LeaseOperation{IssuerPrivateState: state}, true},
		{"nothing before the agreement", cw.Explicit, false, &pb.LeaseOperation{}, true},
		{"handle before the agreement", cw.Explicit, false, &pb.LeaseOperation{RevocationHandle: handle}, false},
		{"handle after it", cw.Explicit, true, &pb.LeaseOperation{RevocationHandle: handle}, true},
		{"handle after it, verified", cw.Verified, true, &pb.LeaseOperation{RevocationHandle: handle}, true},
		{"state after it", cw.Explicit, true, &pb.LeaseOperation{IssuerPrivateState: state}, false},
		{"both after it", cw.Verified, true, &pb.LeaseOperation{IssuerPrivateState: state, RevocationHandle: handle}, false},
		{"nothing after it", cw.Verified, true, &pb.LeaseOperation{}, false},
		{"a handle over the limit", cw.Verified, true, &pb.LeaseOperation{RevocationHandle: long}, false},
		{"state of a ttl-bound issuer after it", cw.TTLBound, true, &pb.LeaseOperation{IssuerPrivateState: state}, true},
		{"handle of a ttl-bound issuer after it", cw.TTLBound, true, &pb.LeaseOperation{RevocationHandle: handle}, false},
		{"nothing of a ttl-bound issuer after it", cw.TTLBound, true, &pb.LeaseOperation{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, admitsLeaseAddress(&pb.Issuer{RevocationClass: tc.class}, tc.agreed, tc.frame))
		})
	}
	require.False(t, admitsLeaseAddress(nil, true, &pb.LeaseOperation{RevocationHandle: handle}), "an unknown issuer")
}

// What a lease says of how it is revoked, for each issuer and agreement: where leases state it, exactly a handle
// within the limit or the statement that the lease is unrevocable; everywhere else, neither.
func TestAdmitsRevocationState(t *testing.T) {
	handle := []byte(handleCanary)
	atLimit := bytes.Repeat([]byte("h"), cw.MaxRevocationHandleBytes)
	overLimit := bytes.Repeat([]byte("h"), cw.MaxRevocationHandleBytes+1)
	for _, tc := range []struct {
		name        string
		class       string
		agreed      bool
		handle      []byte
		unrevocable bool
		want        bool
	}{
		{"nothing before the agreement", cw.Explicit, false, nil, false, true},
		{"a handle before the agreement", cw.Explicit, false, handle, false, false},
		{"the statement before the agreement", cw.Explicit, false, nil, true, false},
		{"a handle after it", cw.Explicit, true, handle, false, true},
		{"a handle after it, verified", cw.Verified, true, handle, false, true},
		{"a handle at the limit", cw.Explicit, true, atLimit, false, true},
		{"a handle over the limit", cw.Explicit, true, overLimit, false, false},
		{"the statement after it", cw.Explicit, true, nil, true, true},
		{"the statement after it, verified", cw.Verified, true, nil, true, true},
		{"nothing after it", cw.Explicit, true, nil, false, false},
		{"both after it", cw.Explicit, true, handle, true, false},
		{"a handle of a ttl-bound issuer after it", cw.TTLBound, true, handle, false, false},
		{"the statement of a ttl-bound issuer after it", cw.TTLBound, true, nil, true, false},
		{"nothing of a ttl-bound issuer after it", cw.TTLBound, true, nil, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want,
				admitsRevocationState(&pb.Issuer{RevocationClass: tc.class}, tc.agreed, tc.handle, tc.unrevocable))
		})
	}
	require.False(t, admitsRevocationState(nil, true, nil, true), "an unknown issuer states no revocation")
}

// Dropping or refusing a handle never touches the value the issuer returned, whether it returned a lease or
// a pointer to one, and never changes any other result.
func TestWithRevocationHandleLeavesTheIssuersValueAlone(t *testing.T) {
	revoking := &pb.Issuer{RevocationClass: cw.Verified}
	plain := &pb.Issuer{RevocationClass: cw.TTLBound}
	old := &pluginServer{}
	require.NoError(t, old.agreement.install(testRoles()))
	current := &pluginServer{}
	require.NoError(t, current.agreement.install(currentOffer()))
	handle := []byte(handleCanary)

	lease := IssuedLease{RevocationHandle: handle}
	out, err := old.withRevocationHandle(revoking, lease, nil)
	require.NoError(t, err)
	require.Empty(t, issuedLease(t, out).RevocationHandle)
	require.Equal(t, handle, lease.RevocationHandle, "the issuer's own value is not changed")

	pointer := &IssuedLease{RevocationHandle: handle}
	out, err = old.withRevocationHandle(revoking, pointer, nil)
	require.NoError(t, err)
	require.Empty(t, issuedLease(t, out).RevocationHandle)
	require.Equal(t, handle, pointer.RevocationHandle)

	out, err = old.withRevocationHandle(revoking, IssuedLease{}, nil)
	require.NoError(t, err)
	require.Equal(t, IssuedLease{}, out, "a lease with no handle is delivered as it was")

	marked := IssuedLease{RevocationHandle: handle, Unrevocable: true}
	out, err = old.withRevocationHandle(revoking, marked, nil)
	require.NoError(t, err)
	require.Equal(t, IssuedLease{}, out, "toward an older host the handle and the statement are both dropped")
	require.True(t, marked.Unrevocable)
	require.Equal(t, handle, marked.RevocationHandle, "the issuer's own value is not changed")

	pending := Pending{Handle: []byte("ticket"), RetryAfter: time.Second}
	out, err = current.withRevocationHandle(revoking, pending, nil)
	require.NoError(t, err)
	require.Equal(t, pending, out, "a continuation names no lease")
	out, err = current.withRevocationHandle(revoking, (*IssuedLease)(nil), nil)
	require.NoError(t, err)
	typedNil, ok := out.(*IssuedLease)
	require.True(t, ok)
	require.Nil(t, typedNil)
	_, err = current.withRevocationHandle(revoking, lease, ErrInvalidMaterial)
	require.ErrorIs(t, err, ErrInvalidMaterial, "an error from the issuer is the issuer's")

	out, err = current.withRevocationHandle(revoking, pointer, nil)
	require.NoError(t, err)
	require.Same(t, pointer, out, "an admitted handle is delivered as it was returned")
	out, err = current.withRevocationHandle(revoking, IssuedLease{Unrevocable: true}, nil)
	require.NoError(t, err)
	require.Equal(t, IssuedLease{Unrevocable: true}, out, "an admitted statement is delivered as it was returned")
	for _, refused := range []struct {
		d     *pb.Issuer
		lease IssuedLease
	}{
		{revoking, IssuedLease{}},
		{revoking, IssuedLease{RevocationHandle: bytes.Repeat([]byte("h"), cw.MaxRevocationHandleBytes+1)}},
		{plain, lease},
		{plain, IssuedLease{Unrevocable: true}},
		{revoking, marked},
	} {
		_, err = current.withRevocationHandle(refused.d, refused.lease, nil)
		require.ErrorIs(t, err, errInvalidRevocationHandle)
		require.Equal(t, codes.DataLoss, providerClass(err))
	}
	_, err = current.withRevocationHandle(plain, IssuedLease{}, nil)
	require.NoError(t, err)
}

// The handle of a renewal replaces the earlier one, and is read from the renewal's own reply.
func TestARenewalStatesItsHandleAgain(t *testing.T) {
	clock := timeutil.NewFakeClock()
	var made atomic.Int32
	lease := func() IssuedLease {
		l := revocableLease(clock)
		l.RevocationHandle = []byte(handleCanary + "-" + strconv.Itoa(int(made.Add(1))))
		return l
	}
	f, _ := boundExtended(t, clock, revocationOpts(clock, lease, make(chan namedLease, 1)), currentOffer(),
		fixtureConfig{}, rejectCallbacks{})
	first, err := f.client.Issue(t.Context(), testIssue())
	require.NoError(t, err)
	second, err := f.client.Renew(t.Context(), testOperation())
	require.NoError(t, err)
	require.Equal(t, []byte(handleCanary+"-1"), issuedLease(t, first).RevocationHandle)
	require.Equal(t, []byte(handleCanary+"-2"), issuedLease(t, second).RevocationHandle)
}

// A lease which nothing can end early states so in place of a handle. It is delivered as it was stated: the
// statement and no handle, which the host settles without a call. A renewal restates it, whichever way, and
// replaces the statement of the lease before it. The statement is not an empty handle: a lease whose handle
// was only forgotten is still refused (see TestTheRevocationHandleOfALeaseIsHeldToTheAgreement).
func TestAnUnrevocableLeaseNeedsNoHandle(t *testing.T) {
	clock := timeutil.NewFakeClock()
	var made atomic.Int32
	lease := func() IssuedLease { // The first lease carries a handle, the next is unrevocable, and so on.
		l := revocableLease(clock)
		if made.Add(1)%2 == 0 {
			l.RevocationHandle, l.Unrevocable = nil, true
		}
		return l
	}
	f, _ := boundExtended(t, clock, revocationOpts(clock, lease, make(chan namedLease, 1)), currentOffer(),
		fixtureConfig{}, rejectCallbacks{})
	ctx := t.Context()

	first, err := f.client.Issue(ctx, testIssue())
	require.NoError(t, err)
	require.Equal(t, []byte(handleCanary), issuedLease(t, first).RevocationHandle)
	require.False(t, issuedLease(t, first).Unrevocable)
	second, err := f.client.Renew(ctx, testOperation())
	require.NoError(t, err)
	renewed := issuedLease(t, second)
	require.True(t, renewed.Unrevocable, "the statement of a renewal replaces the handle of the lease before it")
	require.Empty(t, renewed.RevocationHandle)
	require.Equal(t, []byte(canary), renewed.IssuerPrivateState, "a lease which cannot be revoked can be renewed")

	// The frames, as another implementation of the host would read them.
	reply, err := f.wire.Issue(ctx, rawIssue(testIssue()))
	require.NoError(t, err)
	require.Equal(t, []byte(handleCanary), reply.GetIssued().GetRevocationHandle())
	require.False(t, reply.GetIssued().GetUnrevocable())
	reply, err = f.wire.Renew(ctx, toOperation(testOperation()))
	require.NoError(t, err)
	require.True(t, reply.GetIssued().GetUnrevocable())
	require.Empty(t, reply.GetIssued().GetRevocationHandle())

	// With no handle there is nothing to name the lease by: no Revoke reaches the issuer.
	_, err = f.client.Revoke(ctx, withHandle(nil))
	require.Equal(t, codes.InvalidArgument, status.Code(err))
}

// The SDK refuses the one mistake in a handle which it can see: the credential the lease carries, inside it. A
// secret field of the material, at least cw.MinSecretLeakBytes long, which appears in the handle as exact bytes
// fails Issue and Renew with DataLoss on both sides. It is a guard and not a proof: a handle which merely encodes
// the secret passes, a nonsecret field may be in it, and a shorter value could be there by chance.
func TestAHandleWhichHoldsASecretOfTheLeaseIsRefused(t *testing.T) {
	const secret = "secret-token-value"
	for _, tc := range []struct {
		name, secret, handle string
		want                 codes.Code
	}{
		{"a lease ID and a server", secret, "lease-42@vault.example.test", codes.OK},
		{"the secret as the handle", secret, secret, codes.DataLoss},
		{"the secret inside the handle", secret, "lease-42/" + secret + "@vault.example.test", codes.DataLoss},
		{"a part of the secret", secret, "lease-secret-token", codes.OK},
		{"a nonsecret field of the material", secret, "lease-read-write", codes.OK},
		{"a secret of the shortest length", "12345678", "lease-12345678", codes.DataLoss},
		{"a secret below it", "1234567", "lease-1234567", codes.OK},
	} {
		// A declared type, and a canonical one which the plugin declares nothing of.
		for _, produces := range []string{fixtureType, TypeBearer} {
			t.Run(tc.name+"/"+produces, func(t *testing.T) {
				clock := timeutil.NewFakeClock()
				material := Material{"token": []byte(tc.secret)}
				if produces == fixtureType {
					material["scope"] = []byte("read-write")
				}
				opts := revocationOpts(clock, func() IssuedLease {
					lease := Issued(material, Until(clock.Now().Add(time.Minute)))
					lease.IssuerPrivateState, lease.Renewable = []byte(canary), true
					lease.RevocationHandle = []byte(tc.handle)
					return lease
				}, make(chan namedLease, 1))
				if produces == fixtureType {
					opts.Types[0].Fields = []Field{{Name: "scope"}}
					opts.Types[0].Validate = func(context.Context, Material) error { return nil }
				} else {
					opts.Types = nil
				}
				opts.Issuers[0].Produces = produces
				f, _ := boundExtended(t, clock, opts, currentOffer(), fixtureConfig{}, rejectCallbacks{})
				ctx := t.Context()

				_, issueErr := f.client.Issue(ctx, testIssue())
				_, renewErr := f.client.Renew(ctx, testOperation())
				_, rawIssueErr := f.wire.Issue(ctx, rawIssue(testIssue()))
				_, rawRenewErr := f.wire.Renew(ctx, toOperation(testOperation()))
				for _, err := range []error{issueErr, renewErr, rawIssueErr, rawRenewErr} {
					require.Equal(t, tc.want, status.Code(err))
				}
			})
		}
	}
}
