package credential //nolint:testpackage // Exercise both sides of the private authenticated transport fixture.

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/durationpb"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// Replace only a successful operation, after the foreign handler checked its
// original result. Negotiation and declarations still use the same mTLS connection.
func replaceOperationReply(frame func(string) proto.Message) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, in any, _ *grpc.UnaryServerInfo, next grpc.UnaryHandler) (any, error) {
		out, err := next(ctx, in)
		if op, ok := in.(interface{ GetOperationId() string }); ok && err == nil {
			return frame(op.GetOperationId()), nil
		}
		return out, err
	}
}

func checkOutputPeers(
	t *testing.T, clock timeutil.Clock, author, peer PluginOpts, frame func(string) proto.Message,
	check func(t *testing.T, client *PluginClient, invalid codes.Code, author bool),
) {
	t.Helper()
	for _, side := range []struct {
		name        string
		opts        PluginOpts
		interceptor grpc.UnaryServerInterceptor
		invalid     codes.Code
	}{
		{"author", author, nil, codes.DataLoss},
		{"peer", peer, replaceOperationReply(frame), codes.DataLoss},
	} {
		t.Run(side.name, func(t *testing.T) {
			cfg := fixtureConfig{bound: true, interceptor: side.interceptor}
			if side.interceptor != nil {
				cfg.foreign = uncheckedPeer(t, clock, side.opts)
			}
			client := newFixture(t, clock, side.opts, cfg).client
			handshake(t, client)
			check(t, client, side.invalid, side.name == "author")
		})
	}
}

type leaseOutputCase struct {
	result     IssueResult
	requestTTL time.Duration
	valid      bool
}

func leaseOutputCases(now time.Time) map[string]leaseOutputCase {
	static := Issued(testMaterial(), Static())
	unknown := Issued(testMaterial(), UnknownUntilRejected())
	boundedStatic, boundedUnknown := static, unknown
	boundedStatic.MaxTTL, boundedUnknown.MaxTTL = time.Hour, time.Hour
	extra := testMaterial() // Keep every required field; only the legal but undeclared key is wrong.
	extra["other"] = []byte("extra")
	field := make([]byte, cw.MaxMaterialBytes+1)
	state := make([]byte, cw.MaxPrivateStateBytes+1)
	handle := make([]byte, cw.MaxPendingBytes+1)
	fieldValue := func(b []byte) IssuedLease {
		m := testMaterial()
		m["payload"] = b
		return Issued(m, Static())
	}
	private := func(b []byte) IssuedLease {
		v := static
		v.IssuerPrivateState = b
		return v
	}
	finite := func(lifetime, maxTTL time.Duration) IssuedLease {
		v := Issued(testMaterial(), Until(now.Add(lifetime)))
		v.MaxTTL = maxTTL
		return v
	}
	renewable := static
	renewable.Renewable, renewable.RenewAfter = true, now.Add(time.Minute)
	outsideRange := time.Date(10000, time.January, 1, 0, 0, 0, 0, time.UTC)
	badHint := renewable
	badHint.RenewAfter = outsideRange
	return map[string]leaseOutputCase{
		"static":                   {static, 0, true},
		"unknown":                  {unknown, 0, true},
		"extra-field":              {Issued(extra, Static()), 0, false},
		"missing-required":         {Issued(Material{"payload": {1}}, Static()), 0, false},
		"empty-required":           {Issued(Material{"payload": {1}, "token": {}}, Static()), 0, false},
		"field-at-limit":           {fieldValue(field[:cw.MaxMaterialBytes]), 0, true},
		"field-over-limit":         {fieldValue(field), 0, false},
		"state-at-limit":           {private(state[:cw.MaxPrivateStateBytes]), 0, true},
		"state-over-limit":         {private(state), 0, false},
		"no-expiry":                {Issued(testMaterial(), Expiry{}), 0, false},
		"expiry-out-of-range":      {Issued(testMaterial(), Until(outsideRange)), 0, false},
		"expiry-now":               {finite(0, 0), 0, false},
		"expiry-next-nanosecond":   {finite(time.Nanosecond, 0), 0, true},
		"static-with-request-ttl":  {static, time.Hour, false},
		"unknown-with-request-ttl": {unknown, time.Hour, false},
		"static-with-issuer-ttl":   {boundedStatic, 0, false},
		"unknown-with-issuer-ttl":  {boundedUnknown, 0, false},
		"at-request-horizon":       {finite(time.Hour, 0), time.Hour, true},
		"past-request-horizon":     {finite(time.Hour+time.Nanosecond, 0), time.Hour, false},
		"at-issuer-horizon":        {finite(time.Hour, time.Hour), 0, true},
		"past-issuer-horizon":      {finite(time.Hour+time.Nanosecond, time.Hour), 0, false},
		"matching-ttl-horizons":    {finite(time.Hour, time.Hour), time.Hour, true},
		"issuer-ttl-over-request":  {finite(time.Minute, time.Hour+time.Nanosecond), time.Hour, false},
		"negative-issuer-ttl":      {finite(time.Minute, -time.Nanosecond), 0, false},
		"renewable-with-renew":     {renewable, 0, true},
		"renew-after-out-of-range": {badHint, 0, false},
		"pending-at-limit":         {Pending{Handle: handle[:cw.MaxPendingBytes], RetryAfter: time.Second}, 0, true},
		"pending-over-limit":       {Pending{Handle: handle, RetryAfter: time.Second}, 0, false},
		"empty-pending-handle":     {Pending{RetryAfter: time.Second}, 0, false},
		"missing-retry":            {Pending{Handle: handle[:1]}, 0, false},
		"negative-retry":           {Pending{Handle: handle[:1], RetryAfter: -time.Nanosecond}, 0, false},
		"no-outcome":               {nil, 0, false},
	}
}

func TestIssueAndRenewOutputContracts(t *testing.T) {
	clock := timeutil.NewFakeClock()
	cases := leaseOutputCases(clock.Now())
	result := func(id string) IssueResult { return cases[id].result }
	checkLeasePeers(t, clock, true, result, func(t *testing.T, client *PluginClient, invalid codes.Code, author bool) {
		for _, method := range leaseOutputMethods(client) {
			for id, tc := range cases {
				t.Run(method.name+"/"+id, func(t *testing.T) {
					got, err := method.call(t.Context(), id, tc.requestTTL)
					if !tc.valid {
						require.Equal(t, invalid, status.Code(err))
						require.Nil(t, got)
						return
					}
					require.NoError(t, err)
					if !reflect.DeepEqual(got, tc.result) {
						t.Fatal("accepted lease or continuation changed in transit")
					}
				})
			}
		}
	})
}

func leaseOutputOpts(clock timeutil.Clock, renews bool, result func(string) IssueResult) PluginOpts {
	opts := testOpts(clock)
	opts.Types[0].Fields = append(opts.Types[0].Fields, Field{Name: "payload"})
	issuer := &opts.Issuers[0]
	issuer.Issue = func(_ context.Context, req IssueRequest) (IssueResult, error) {
		return result(req.OperationID), nil
	}
	issuer.Renew = nil
	if renews {
		issuer.Renew = func(_ context.Context, op LeaseOperation) (IssueResult, error) {
			return result(op.OperationID), nil
		}
	}
	return opts
}

func checkLeasePeers(
	t *testing.T, clock timeutil.Clock, renews bool, result func(string) IssueResult,
	check func(t *testing.T, client *PluginClient, invalid codes.Code, author bool),
) {
	t.Helper()
	author := leaseOutputOpts(clock, renews, result)
	peer := leaseOutputOpts(clock, renews, func(string) IssueResult {
		return Issued(testMaterial(), Until(clock.Now().Add(time.Nanosecond)))
	})
	frame := func(id string) proto.Message {
		if reply := resultFrame(result(id)); reply != nil {
			return reply
		}
		return &pb.IssueResult{Version: protocol.Version} // Missing only the required outcome.
	}
	checkOutputPeers(t, clock, author, peer, frame, check)
}

type leaseOutputMethod struct {
	name string
	call func(context.Context, string, time.Duration) (IssueResult, error)
}

func leaseOutputMethods(p *PluginClient) []leaseOutputMethod {
	return []leaseOutputMethod{
		{"Issue", func(ctx context.Context, id string, ttl time.Duration) (IssueResult, error) {
			r := testIssue()
			r.OperationID, r.MaxTTL = id, ttl
			return p.Issue(ctx, r)
		}},
		{"Renew", func(ctx context.Context, id string, ttl time.Duration) (IssueResult, error) {
			r := testOperation()
			r.OperationID, r.MaxTTL = id, ttl
			return p.Renew(ctx, r)
		}},
	}
}

func TestLeaseTTLUsesLocalReceipt(t *testing.T) {
	const ttl, transit = time.Minute, time.Second
	hostClock, pluginClock := timeutil.NewFakeClock(), timeutil.NewFakeClock()
	cases := map[string]struct {
		extra, work  time.Duration
		author, peer codes.Code
	}{
		"at-bound":   {0, 0, codes.OK, codes.OK},
		"over-bound": {time.Nanosecond, 0, codes.DataLoss, codes.DataLoss},
		// Issuer work cannot extend the plugin's bound. The same raw reply
		// fits the host's remaining-TTL bound when it arrives a second later.
		"issuer-work": {time.Nanosecond, time.Second, codes.DataLoss, codes.OK},
	}
	result := func(id string) IssueResult {
		tc := cases[id]
		lease := Issued(testMaterial(), Until(pluginClock.Now().Add(ttl+tc.extra)))
		lease.MaxTTL = ttl
		pluginClock.Advance(tc.work)
		hostClock.Advance(transit + tc.work)
		return lease
	}
	checkLeasePeers(t, pluginClock, true, result, func(t *testing.T, client *PluginClient, invalid codes.Code, author bool) {
		client.clock = hostClock
		for _, method := range leaseOutputMethods(client) {
			for id, tc := range cases {
				t.Run(method.name+"/"+id, func(t *testing.T) {
					sent := hostClock.Now()
					pluginClock.Advance(transit) // Plugin receives at sent+1s; host still sends at sent.
					got, err := method.call(t.Context(), id, ttl)
					want := tc.author
					if !author {
						want = tc.peer
					}
					require.Equal(t, want, status.Code(err))
					if want != codes.OK {
						require.Nil(t, got)
						return
					}
					lease, ok := got.(IssuedLease)
					require.True(t, ok)
					require.Equal(t, Until(sent.Add(transit+ttl+tc.extra)), lease.Expiry)
				})
			}
		}
	})
}

func TestRenewableOutputRequiresDeclaredRenew(t *testing.T) {
	clock := timeutil.NewFakeClock()
	result := func(id string) IssueResult {
		v := Issued(testMaterial(), Static())
		v.Renewable = id == "renewable"
		return v
	}
	checkLeasePeers(t, clock, false, result, func(t *testing.T, client *PluginClient, invalid codes.Code, author bool) {
		r := testIssue()
		r.MaxTTL, r.OperationID = 0, "fixed"
		_, err := client.Issue(t.Context(), r)
		require.NoError(t, err)
		r.OperationID = "renewable"
		got, err := client.Issue(t.Context(), r)
		require.Equal(t, invalid, status.Code(err))
		require.Nil(t, got)
		_, err = client.Renew(t.Context(), testOperation())
		require.Equal(t, codes.Unimplemented, status.Code(err))
	})
}

func TestPeerLeaseDurationsMustFitGo(t *testing.T) {
	clock := timeutil.NewFakeClock()
	// One second past the largest whole seconds in a Go duration is still a valid protobuf duration.
	overflow := &durationpb.Duration{Seconds: int64(time.Duration(1<<63-1)/time.Second) + 1}
	frame := func(id string) proto.Message {
		if id == "retry" {
			r := pendingFrame(Pending{Handle: []byte("ticket"), RetryAfter: time.Second})
			r.GetPending().RetryAfter = overflow
			return r
		}
		r := issuedFrame(Issued(testMaterial(), Until(clock.Now().Add(time.Minute))))
		r.GetIssued().MaxTtl = overflow
		return r
	}
	opts := testOpts(clock)
	cfg := fixtureConfig{bound: true, foreign: uncheckedPeer(t, clock, opts), interceptor: replaceOperationReply(frame)}
	client := newFixture(t, clock, opts, cfg).client
	handshake(t, client)
	for _, method := range leaseOutputMethods(client) {
		for _, id := range []string{"retry", "ttl"} {
			got, err := method.call(t.Context(), id, 0) // No independent host TTL bound.
			require.Equalf(t, codes.DataLoss, status.Code(err), "%s %s", method.name, id)
			require.Nil(t, got)
		}
	}
}
