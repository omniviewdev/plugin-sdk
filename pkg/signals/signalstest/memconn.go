package signalstest

import (
	"context"
	"errors"
	"io"
	"path"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
)

// memConn is a connection to the plugin glue of this SDK that is served in the process: the host's signalsplugin.Client
// on one end and the service that signalsplugin.RegisterServer registers, with its admission of the raw bytes, on the
// other. Each message is marshaled on one side and decoded on the other, as the wire does it, so the glue runs as it
// would between two processes. It holds no timer and no goroutine of its own beyond the handler of each stream, so a
// test in a synctest bubble sees only what the code under test does.
type memConn struct {
	desc *grpc.ServiceDesc
	impl any
	// handlers counts the handlers of the streams that are running.
	handlers sync.WaitGroup
}

var _ grpc.ClientConnInterface = (*memConn)(nil)

// RegisterService is what signalsplugin.RegisterServer registers the service with.
func (c *memConn) RegisterService(desc *grpc.ServiceDesc, impl any) { c.desc, c.impl = desc, impl }

// newMemConn returns a connection to the signals service of the provider, and the client of it.
func newMemConn(p signals.Provider, options ...signalsplugin.ServerOption) (*memConn, *signalsplugin.Client) {
	c := &memConn{}
	signalsplugin.RegisterServer(c, p, options...)
	return c, signalsplugin.NewClient(c)
}

// stopped waits until the handlers of every stream have returned, or ctx ends. It reports which.
func (c *memConn) stopped(ctx context.Context) bool {
	done := make(chan struct{})
	go func() {
		c.handlers.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-ctx.Done():
		return false
	}
}

var errNotMessage = errors.New("signalstest: the connection carries protobuf messages")

func message(m any) (proto.Message, error) {
	pm, ok := m.(proto.Message)
	if !ok {
		return nil, errNotMessage
	}
	return pm, nil
}

// Invoke runs a unary call through the handler of the service, with the request as bytes and the reply read through
// the codec that the call chose, which is where the client admits what the plugin sent.
func (c *memConn) Invoke(ctx context.Context, method string, args, reply any, opts ...grpc.CallOption) error {
	for i := range c.desc.Methods {
		if c.desc.Methods[i].MethodName != path.Base(method) {
			continue
		}
		return c.call(ctx, &c.desc.Methods[i], args, reply, opts)
	}
	return status.Error(codes.Unimplemented, "")
}

func (c *memConn) call(
	ctx context.Context, method *grpc.MethodDesc, args, reply any, opts []grpc.CallOption,
) error {
	request, err := message(args)
	if err != nil {
		return err
	}
	data, err := proto.Marshal(request)
	if err != nil {
		return err
	}
	out, err := method.Handler(c.impl, ctx, func(v any) error {
		target, decodeErr := message(v)
		if decodeErr != nil {
			return decodeErr
		}
		return proto.Unmarshal(data, target)
	}, nil)
	if err != nil {
		return err
	}
	answer, err := message(out)
	if err != nil {
		return err
	}
	bytes, err := proto.Marshal(answer)
	if err != nil {
		return err
	}
	for _, opt := range opts {
		if forced, ok := opt.(grpc.ForceCodecV2CallOption); ok {
			return forced.CodecV2.Unmarshal(mem.BufferSlice{mem.SliceBuffer(bytes)}, reply)
		}
	}
	target, err := message(reply)
	if err != nil {
		return err
	}
	return proto.Unmarshal(bytes, target)
}

// NewStream runs the stream handler of the service in a goroutine, with the two ends of a pipe between it and the
// client. The end of the client's context ends the stream, as the end of a call does.
func (c *memConn) NewStream(
	ctx context.Context, _ *grpc.StreamDesc, method string, _ ...grpc.CallOption,
) (grpc.ClientStream, error) {
	for i := range c.desc.Streams {
		if c.desc.Streams[i].StreamName != path.Base(method) {
			continue
		}
		serverCtx, cancel := context.WithCancel(ctx)
		s := &pipe{
			toServer: make(chan []byte), toClient: make(chan []byte), clientCtx: ctx, serverCtx: serverCtx,
		}
		c.handlers.Add(1)
		go func() {
			defer c.handlers.Done()
			defer cancel()
			s.err = c.desc.Streams[i].Handler(c.impl, &serverEnd{s})
			close(s.toClient)
		}()
		return &clientEnd{s}, nil
	}
	return nil, status.Error(codes.Unimplemented, "")
}

// pipe is the two ends of one stream. err is the handler's return, which is read after toClient is closed.
type pipe struct {
	toServer, toClient chan []byte
	clientCtx          context.Context
	serverCtx          context.Context
	err                error
}

func send(m any, to chan<- []byte, ended ...<-chan struct{}) error {
	pm, err := message(m)
	if err != nil {
		return err
	}
	data, err := proto.Marshal(pm)
	if err != nil {
		return err
	}
	select {
	case to <- data:
		return nil
	case <-ended[0]:
		return io.EOF
	case <-ended[1]:
		return status.FromContextError(context.Canceled).Err()
	}
}

func receive(m any, from <-chan []byte, done <-chan struct{}, ctxErr func() error) (bool, error) {
	select {
	case data, ok := <-from:
		if !ok {
			return false, nil
		}
		pm, err := message(m)
		if err != nil {
			return true, err
		}
		return true, proto.Unmarshal(data, pm)
	case <-done:
		return true, status.FromContextError(ctxErr()).Err()
	}
}

type clientEnd struct{ s *pipe }

func (c *clientEnd) Header() (metadata.MD, error) { return nil, nil } //nolint:nilnil // The pipe has no headers.
func (c *clientEnd) Trailer() metadata.MD         { return nil }
func (c *clientEnd) CloseSend() error             { return nil }
func (c *clientEnd) Context() context.Context     { return c.s.clientCtx }

func (c *clientEnd) SendMsg(m any) error {
	return send(m, c.s.toServer, c.s.serverCtx.Done(), c.s.clientCtx.Done())
}

func (c *clientEnd) RecvMsg(m any) error {
	open, err := receive(m, c.s.toClient, c.s.clientCtx.Done(), c.s.clientCtx.Err)
	if !open {
		if c.s.err == nil {
			return io.EOF
		}
		return c.s.err
	}
	return err
}

type serverEnd struct{ s *pipe }

var errPipe = errors.New("signalstest: the server's end of the stream has no headers")

func (e *serverEnd) SetHeader(metadata.MD) error  { return errPipe }
func (e *serverEnd) SendHeader(metadata.MD) error { return errPipe }
func (e *serverEnd) SetTrailer(metadata.MD)       {}
func (e *serverEnd) Context() context.Context     { return e.s.serverCtx }

func (e *serverEnd) SendMsg(m any) error {
	return send(m, e.s.toClient, e.s.serverCtx.Done(), e.s.serverCtx.Done())
}

func (e *serverEnd) RecvMsg(m any) error {
	_, err := receive(m, e.s.toServer, e.s.serverCtx.Done(), e.s.serverCtx.Err)
	return err
}
