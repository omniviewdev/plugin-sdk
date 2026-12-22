package signalsplugin

import (
	"context"
	"errors"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/runtime/protoiface"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// Both ends read a message of the signals wire through the raw admission of pkg/signals (signals.AdmitWire) before a
// generated decoder allocates for any of it: the server for what the host sends, which is read strictly, and the
// client for what a plugin sends, which is read leniently.

// callOptions bound what a call sends and what it receives to the cap of a message of the signals wire. gRPC refuses a
// message over the receive cap from its length alone, before it reads the message.
func callOptions() []grpc.CallOption {
	return []grpc.CallOption{
		grpc.MaxCallSendMsgSize(signals.MaxWireMessageBytes),
		grpc.MaxCallRecvMsgSize(signals.MaxWireMessageBytes),
	}
}

// admission is the message that a server hands to gRPC to decode a request into. It is an empty message to every reader
// but one: the decoder of the protobuf runtime asks a message for its own method of reading, and this message's reads
// the bytes through AdmitWire, and only then into the request, so that a refused message costs a decoder nothing and
// a provider nothing. The bytes are checked where they are, and not copied.
type admission struct {
	// Message is that of an empty message, which gives this one the rest of the interface that a message has.
	protoreflect.Message
	name string
	into proto.Message
	err  error
	// size is the bytes of the message on the wire, which a stream charges to the credit of a session.
	size    int
	methods protoiface.Methods
}

func newAdmission(into proto.Message) *admission {
	a := &admission{
		Message: (&emptypb.Empty{}).ProtoReflect(),
		name:    string(into.ProtoReflect().Descriptor().FullName()),
		into:    into,
	}
	a.methods = protoiface.Methods{Unmarshal: a.unmarshal}
	return a
}

func (a *admission) ProtoReflect() protoreflect.Message   { return a }
func (a *admission) Interface() protoreflect.ProtoMessage { return a }
func (a *admission) ProtoMethods() *protoiface.Methods    { return &a.methods }
func (a *admission) unmarshal(in protoiface.UnmarshalInput) (protoiface.UnmarshalOutput, error) {
	out := protoiface.UnmarshalOutput{Flags: protoiface.UnmarshalInitialized}
	a.size = len(in.Buf)
	if err := signals.AdmitWire(a.name, in.Buf); err != nil {
		a.err = err
		// The refusal is the handler's to answer, as InvalidArgument: a codec's own error would reach the caller as a
		// status of gRPC's, and the request would be refused by what the decoder says and not by the SDK.
		return out, nil //nolint:nilerr // The refusal is kept in a.err for the handler.
	}
	return out, proto.UnmarshalOptions{Resolver: in.Resolver}.Unmarshal(in.Buf, a.into)
}

// admitted is the handler of a unary method whose request is admitted whole before it is decoded. A request that is
// refused reaches the caller as InvalidArgument and no code of the provider has run.
func admitted[T any, PT interface {
	*T
	proto.Message
}, Reply any](
	method string, call func(*Server, context.Context, PT) (Reply, error),
) grpc.MethodHandler {
	return func(
		srv any, ctx context.Context, decode func(any) error, interceptor grpc.UnaryServerInterceptor,
	) (any, error) {
		request := PT(new(T))
		admit := newAdmission(request)
		if err := decode(admit); err != nil {
			// What the decoder says is a sentence of gRPC's about the bytes, and holds none of them, but the host is
			// told the SDK's sentence all the same.
			return nil, status.Error(codes.InvalidArgument, signals.FailInvalid.Sentence())
		}
		if admit.err != nil {
			return nil, requestRefused(admit.err)
		}
		server, ok := srv.(*Server)
		if !ok {
			return nil, status.Error(codes.Internal, signals.FailInternal.Sentence())
		}
		handler := func(ctx context.Context, message any) (any, error) {
			decoded, typed := message.(PT)
			if !typed {
				return nil, status.Error(codes.Internal, signals.FailInternal.Sentence())
			}
			reply, err := call(server, ctx, decoded)
			if err != nil {
				return nil, err
			}
			return reply, nil
		}
		if interceptor == nil {
			return handler(ctx, request)
		}
		return interceptor(ctx, request, &grpc.UnaryServerInfo{
			Server:     srv,
			FullMethod: "/" + signalspb.SignalsPlugin_ServiceDesc.ServiceName + "/" + method,
		}, handler)
	}
}

// replyCodec is the codec of one call of the client. It marshals as the protobuf codec does, and reads the reply
// through AdmitWire before it decodes it. A refusal is kept for the call to return, because a codec's own error
// reaches the caller as a status of gRPC's.
type replyCodec struct {
	err error
}

var _ encoding.CodecV2 = (*replyCodec)(nil)

func (c *replyCodec) Name() string { return "proto" }

func (c *replyCodec) Marshal(v any) (mem.BufferSlice, error) {
	return encoding.GetCodecV2("proto").Marshal(v)
}

func (c *replyCodec) Unmarshal(data mem.BufferSlice, v any) error {
	message, ok := v.(proto.Message)
	if !ok {
		return errors.New("signals: the reply is not a message")
	}
	buf := data.MaterializeToBuffer(mem.DefaultBufferPool())
	defer buf.Free()
	raw := buf.ReadOnlyData()
	if err := signals.AdmitWire(string(message.ProtoReflect().Descriptor().FullName()), raw); err != nil {
		c.err = err
		return nil
	}
	return proto.Unmarshal(raw, message)
}
