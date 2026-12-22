package plugin

import (
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	execpb "github.com/omniviewdev/plugin-sdk/proto/v1/exec"
	logspb "github.com/omniviewdev/plugin-sdk/proto/v1/logs"
	metricpb "github.com/omniviewdev/plugin-sdk/proto/v1/metric"
	networkerpb "github.com/omniviewdev/plugin-sdk/proto/v1/networker"
)

// Each independent session wire is admitted at its own constant of the contract table and at no other number. The
// four constants hold one value today; a row that read another package's constant would pass until one of them moves,
// so each row names the constant of its own package and the table below is the one place that says which.
func TestUtilityWireVersionIsTheConstantOfItsOwnPackage(t *testing.T) {
	for _, tc := range []struct {
		name    string
		build   func(version uint32) proto.Message
		current uint32
	}{
		{"exec", func(v uint32) proto.Message { return &execpb.ResourceSessionResponse{ResourceWireVersion: v} },
			contract.ExecSessionWire},
		{"logs", func(v uint32) proto.Message { return &logspb.ResourceLogSessionResponse{ResourceWireVersion: v} },
			contract.LogsSessionWire},
		{"metric", func(v uint32) proto.Message { return &metricpb.ResourceQueryMetricsResponse{ResourceWireVersion: v} },
			contract.MetricSessionWire},
		{"networker", func(v uint32) proto.Message {
			return &networkerpb.ResourcePortForwardSessionResponse{ResourceWireVersion: v}
		}, contract.NetworkerSessionWire},
	} {
		t.Run(tc.name, func(t *testing.T) {
			admit := func(version uint32) error {
				message := tc.build(version)
				data, err := proto.Marshal(message)
				require.NoError(t, err)
				return ValidateWire(data, message.ProtoReflect().Descriptor())
			}
			require.NoError(t, admit(tc.current))
			require.Error(t, admit(tc.current+1))
			require.Error(t, admit(tc.current-1))
		})
	}
}

// The wire version of a utility package is looked up by package, and a package that is not one of the four has none.
func TestUtilityWireVersionOfAPackage(t *testing.T) {
	for _, tc := range []struct {
		descriptor protoreflect.MessageDescriptor
		want       uint32
	}{
		{(&execpb.ResourceSessionResponse{}).ProtoReflect().Descriptor(), contract.ExecSessionWire},
		{(&logspb.ResourceLogSessionResponse{}).ProtoReflect().Descriptor(), contract.LogsSessionWire},
		{(&metricpb.ResourceQueryMetricsResponse{}).ProtoReflect().Descriptor(), contract.MetricSessionWire},
		{(&networkerpb.ResourcePortForwardSessionResponse{}).ProtoReflect().Descriptor(), contract.NetworkerSessionWire},
	} {
		got, ok := utilityWireVersion(tc.descriptor)
		require.True(t, ok, tc.descriptor.FullName())
		require.Equal(t, uint64(tc.want), got, tc.descriptor.FullName())
	}
}
