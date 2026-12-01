package logsv2

import logsv2pb "github.com/omniviewdev/plugin-sdk/proto/v2/logs"

func streamOutputToProto(o *StreamOutput) *logsv2pb.StreamOutput { return &logsv2pb.StreamOutput{} }

func streamOutputFromProto(p *logsv2pb.StreamOutput) StreamOutput { return StreamOutput{} }
