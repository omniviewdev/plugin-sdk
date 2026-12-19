package lifecycle_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/lifecycle"
	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

func TestHealthCheckReportsDegradedReasons(t *testing.T) {
	h := telemetry.NewHealthTracker()
	s := &lifecycle.Server{Health: h}
	check := func() *lifecyclepb.HealthCheckResponse {
		resp, err := s.HealthCheck(t.Context(), &emptypb.Empty{})
		require.NoError(t, err)
		assert.Equal(t, lifecyclepb.ServingStatus_SERVING_STATUS_SERVING, resp.GetStatus())
		return resp
	}
	assert.Equal(t, lifecyclepb.HealthReadiness_HEALTH_READINESS_STARTING, check().GetReadiness())
	h.SetReady()
	resp := check()
	assert.Equal(t, lifecyclepb.HealthReadiness_HEALTH_READINESS_READY, resp.GetReadiness())
	assert.Empty(t, resp.GetReasons())

	h.Degrade(telemetry.HealthQuotaExceeded, telemetry.HealthScopeConnection)
	resp = check()
	assert.Equal(t, lifecyclepb.HealthReadiness_HEALTH_READINESS_DEGRADED, resp.GetReadiness())
	require.Len(t, resp.GetReasons(), 1)
	r := resp.GetReasons()[0]
	assert.Equal(t, lifecyclepb.DegradedReasonCode_DEGRADED_REASON_CODE_QUOTA_EXCEEDED, r.GetCode())
	assert.Equal(t, lifecyclepb.DegradedReasonScope_DEGRADED_REASON_SCOPE_CONNECTION, r.GetScope())
	assert.Equal(t, uint32(1), r.GetCount())

	h.Fail(telemetry.HealthAuthFailed, telemetry.HealthScopePlugin)
	assert.Equal(t, lifecyclepb.HealthReadiness_HEALTH_READINESS_FAILING, check().GetReadiness())
}

// A v1 host knows only field 1 (status). Its parser skips fields 2 and 3 by
// wire type, so the response must keep status as field 1 and add only
// fields the wire format lets an old parser skip.
func TestHealthCheckResponseKeepsStatusFieldForV1Host(t *testing.T) {
	h := telemetry.NewHealthTracker()
	h.SetReady()
	h.Degrade(telemetry.HealthPanicRecovered, telemetry.HealthScopePlugin)
	resp, err := (&lifecycle.Server{Health: h}).HealthCheck(t.Context(), &emptypb.Empty{})
	require.NoError(t, err)
	wire, err := proto.Marshal(resp)
	require.NoError(t, err)
	var status protowire.Number = 1
	var got uint64
	var seen bool
	for len(wire) > 0 {
		num, typ, n := protowire.ConsumeTag(wire)
		require.Positive(t, n)
		wire = wire[n:]
		if num == status {
			v, m := protowire.ConsumeVarint(wire)
			require.Positive(t, m)
			got, seen = v, true
		}
		m := protowire.ConsumeFieldValue(num, typ, wire)
		require.Positive(t, m)
		wire = wire[m:]
	}
	require.True(t, seen)
	assert.Equal(t, uint64(lifecyclepb.ServingStatus_SERVING_STATUS_SERVING), got)
}
