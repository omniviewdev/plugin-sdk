package credential //nolint:testpackage // Observe actual credential request headers before middleware.

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/tap"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

type wireTraceHeaders struct {
	mu   sync.Mutex
	seen map[string][]metadata.MD
}

func (h *wireTraceHeaders) record(ctx context.Context, info *tap.Info) (context.Context, error) {
	if strings.HasPrefix(info.FullMethodName, "/"+cw.Namespace+".") {
		md, _ := metadata.FromIncomingContext(ctx)
		h.mu.Lock()
		if h.seen == nil {
			h.seen = make(map[string][]metadata.MD)
		}
		h.seen[info.FullMethodName] = append(h.seen[info.FullMethodName], md)
		h.mu.Unlock()
	}
	return ctx, nil
}

func (h *wireTraceHeaders) assertLinkOnly(t *testing.T, method string, id trace.TraceID) {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	arrivals := h.seen[method]
	require.NotEmpty(t, arrivals, "no request reached peer for %s", method)
	for i, md := range arrivals {
		require.Len(t, md.Get(traceparent), 1, "%s[%d]", method, i)
		require.Contains(t, md.Get(traceparent)[0], id.String(), "%s[%d]", method, i)
		for _, key := range []string{"baggage", "tracestate", applicationHeader, sdk.MDKeyConnectionID,
			sdk.MDKeyConnectionData, sdk.MDKeyRequesterID, sdk.MDKeyRequestID, sdk.MDKeyResourceKey, sdk.MDKeyProtocolVersion} {
			require.Empty(t, md.Get(key), "%s[%d] carried %s", method, i, key)
		}
		require.NotContains(t, fmt.Sprint(md), canary, "%s[%d]", method, i)
	}
}

func TestPrimaryCredentialMethodsTransmitTraceOnly(t *testing.T) {
	obs := installRPCRecorder(t) // Standard composite TraceContext+Baggage on both ends.
	clock := timeutil.NewFakeClock()
	var headers wireTraceHeaders
	f := configuredBrokerFixture(t, clock, testOpts(clock), brokerConfig{
		fixtureConfig: fixtureConfig{logger: obs.log}, tap: headers.record})
	ctx, parent := otel.Tracer("test").Start(t.Context(), "primary-parent")
	defer parent.End()
	ctx = ambientContext(ctx) // Has both real OTel baggage and a malformed raw baggage header.
	_, err := f.client.Negotiate(ctx, testRoles())
	require.NoError(t, err)
	_, err = f.client.Negotiate(ctx, testRoles())
	require.NoError(t, err) // Both arrivals, not merely the last, are checked below.
	_, err = f.client.Declarations(ctx, fixtureOwner)
	require.NoError(t, err)
	stop, err := f.client.ServeCredentials(ctx, rejectCallbacks{})
	require.NoError(t, err)
	defer stop()
	_, err = f.client.Discover(ctx, fixtureIssuer)
	require.NoError(t, err)
	require.NoError(t, f.client.Validate(ctx, fixtureType, testMaterial()))
	_, err = f.client.Describe(ctx, fixtureType, testMaterial())
	require.NoError(t, err)
	_, err = f.client.Import(ctx, ImportRequest{Type: fixtureType, Document: []byte(canary)})
	require.NoError(t, err)
	_, err = f.client.Issue(ctx, testIssue())
	require.NoError(t, err)
	_, err = f.client.Renew(ctx, testOperation())
	require.NoError(t, err)
	_, err = f.client.Observe(ctx, testOperation())
	require.NoError(t, err)
	_, err = f.client.Revoke(ctx, testOperation())
	require.NoError(t, err)
	err = f.client.AttachSources(ctx, "profile", 1, nil)
	require.Equal(t, codes.FailedPrecondition, status.Code(err), "fixture intentionally has no managed controller")
	for _, m := range pb.CredentialPlugin_ServiceDesc.Methods {
		path := "/" + pb.CredentialPlugin_ServiceDesc.ServiceName + "/" + m.MethodName
		headers.assertLinkOnly(t, path, parent.SpanContext().TraceID())
	}
	headers.assertLinkOnly(t, pb.CredentialBinding_Bind_FullMethodName, parent.SpanContext().TraceID())
}
