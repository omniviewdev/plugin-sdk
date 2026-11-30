// Build this probe with exactly one import: sdk.go, author.go or harness.go.
// Its common imports are generated messages and gRPC, not any SDK service implementation.
package main

import (
	"bytes"
	"fmt"

	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	activitypb "github.com/omniviewdev/plugin-sdk/proto/v1/activity"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
	execpb "github.com/omniviewdev/plugin-sdk/proto/v1/exec"
	hostpb "github.com/omniviewdev/plugin-sdk/proto/v1/hostconnections"
	logspb "github.com/omniviewdev/plugin-sdk/proto/v1/logs"
	metricpb "github.com/omniviewdev/plugin-sdk/proto/v1/metric"
	networkerpb "github.com/omniviewdev/plugin-sdk/proto/v1/networker"
	toolspb "github.com/omniviewdev/plugin-sdk/proto/v1/tools"
)

func main() {
	codec := encoding.GetCodecV2("proto")
	unknown := []byte{0xf8, 0x7f, 1} // Unknown varint field 2047.
	for _, message := range []proto.Message{
		&toolspb.ListToolsRequest{}, &resourcepb.Request{}, &hostpb.CallRequest{}, &pb.Version{},
		&execpb.ResourceSessionResponse{}, &logspb.ResourceLogSessionResponse{},
		&metricpb.FiniteMetricCapabilities{}, &networkerpb.ResourcePortForwardSessionResponse{},
		&activitypb.BindRequest{}, &execpb.SessionOptions{},
	} {
		err := codec.Unmarshal(mem.BufferSlice{mem.SliceBuffer(unknown)}, message)
		m := message.ProtoReflect()
		fmt.Printf("%s accepted=%t retained=%t code=%s\n", m.Descriptor().FullName(), err == nil,
			bytes.Equal(m.GetUnknown(), unknown), status.Code(err))
	}
}
