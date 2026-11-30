package credential //nolint:testpackage // Exercise the real broker and both private transport gates.

import (
	"context"
	"crypto/tls"
	"net"
	"testing"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"github.com/hashicorp/go-plugin/runner"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/stats"
	"google.golang.org/grpc/tap"

	"github.com/omniviewdev/plugin-sdk/internal/credentialwire/channel"
	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/utils/timeutil"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// The binding tests do not grant access to anything. Operation and source
// tests install their own HostService on exactly the same real broker fixture.
type rejectCallbacks struct{}

func (rejectCallbacks) Get(context.Context, []byte) (Lease, error) {
	return Lease{}, classError(codes.PermissionDenied)
}

func (rejectCallbacks) Invalidate(context.Context, []byte, []byte, uint64, RejectionReason) error {
	return classError(codes.PermissionDenied)
}

func (rejectCallbacks) Watch(context.Context, []byte) (Replacement, ReplacementStream, error) {
	return Replacement{}, nil, classError(codes.PermissionDenied)
}

func (rejectCallbacks) Prompt(context.Context, string, Prompt) (PromptDisposition, error) {
	return "", classError(codes.PermissionDenied)
}

type brokerFixture struct {
	wireFixture
	manager            *Manager
	address            net.Addr
	hostTLS, pluginTLS *tls.Config
	retire             func()
}

type brokerConfig struct {
	fixtureConfig
	changeTLS   func(host, plugin *tls.Config)
	tap         tap.ServerInHandle
	stats       stats.Handler
	hostPlugin  *Plugin
	dialOptions func(*Plugin) []grpc.DialOption
}

type fixturePeer interface {
	pb.CredentialPluginServer
	fixtureServer() *pluginServer
}

type brokerPlugin struct {
	*Plugin
	clock   timeutil.Clock
	foreign fixturePeer
}

func (s *pluginServer) fixtureServer() *pluginServer { return s }

func (p *brokerPlugin) GRPCServer(broker *plugin.GRPCBroker, s *grpc.Server) error {
	if p.foreign == nil {
		return p.registerServices(broker, s, p.clock)
	}
	// The hostile peer controls its own data service, but must still complete
	// a valid bind. Use the agreement from that peer's real Negotiate method.
	peer := p.foreign.fixtureServer()
	pb.RegisterCredentialPluginServer(s, p.foreign)
	if independent, ok := p.foreign.(interface {
		fixtureBinding(*plugin.GRPCBroker) pb.CredentialBindingServer
	}); ok {
		pb.RegisterCredentialBindingServer(s, independent.fixtureBinding(broker))
		return nil
	}
	registerBinding(s, peer, broker)
	return nil
}

// go-plugin's default reattach runner waits for the OS PID to exit. In test
// mode that is the test binary itself. Report the in-process Serve lifetime
// instead; no polling, sleeping, fake broker or unjoined process waiter.
type brokerProcess struct {
	cancel context.CancelFunc
	done   <-chan struct{}
}

func (p brokerProcess) Wait(ctx context.Context) error {
	select {
	case <-p.done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p brokerProcess) Kill(context.Context) error { p.cancel(); return nil }
func (brokerProcess) ID() string                   { return "credential-test" }
func (brokerProcess) PluginToHost(n, addr string) (string, string, error) {
	return n, addr, nil
}
func (brokerProcess) HostToPlugin(n, addr string) (string, string, error) {
	return n, addr, nil
}

func newBrokerFixture(t *testing.T, clock timeutil.Clock, opts PluginOpts) *brokerFixture {
	t.Helper()
	return configuredBrokerFixture(t, clock, opts, brokerConfig{})
}

func configuredBrokerFixture(t *testing.T, clock timeutil.Clock, opts PluginOpts, cfg brokerConfig) *brokerFixture {
	t.Helper()
	hostTLS, pluginTLS := testTLSConfig(t, clock), testTLSConfig(t, clock)
	hostRoots, pluginRoots := hostTLS.RootCAs, pluginTLS.RootCAs
	hostTLS.RootCAs, hostTLS.ClientCAs = pluginRoots, pluginRoots
	pluginTLS.RootCAs, pluginTLS.ClientCAs = hostRoots, hostRoots
	if cfg.changeTLS != nil {
		cfg.changeTLS(hostTLS, pluginTLS)
	}
	m, err := NewManager(fixtureOwner, opts)
	require.NoError(t, err)
	var foreign fixturePeer
	if cfg.foreign != nil {
		var ok bool
		foreign, ok = cfg.foreign.(fixturePeer)
		require.True(t, ok, "foreign credential server %T must expose its real agreement", cfg.foreign)
		m = foreign.fixtureServer().manager
	}
	registration := &brokerPlugin{Plugin: &Plugin{Impl: m}, clock: clock, foreign: foreign}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	addr := make(chan *plugin.ReattachConfig, 1)
	log := cfg.logger
	if log == nil {
		log = logging.NewNop()
	}
	go func() {
		defer close(done)
		defer registration.Close()
		plugin.Serve(&plugin.ServeConfig{
			Plugins:     plugin.PluginSet{PluginID: registration},
			TLSProvider: func() (*tls.Config, error) { return pluginTLS, nil },
			Logger:      hclog.NewNullLogger(),
			GRPCServer: func(options []grpc.ServerOption) *grpc.Server {
				options = append(options, grpc.StatsHandler(channel.ConnectionObserver{}))
				if cfg.stats != nil {
					options = append(options, grpc.StatsHandler(cfg.stats))
				}
				if cfg.tap != nil {
					options = append(options, grpc.InTapHandle(cfg.tap))
				}
				if cfg.interceptor != nil {
					options = append(options, grpc.ChainUnaryInterceptor(cfg.interceptor))
				}
				if cfg.foreign != nil {
					return grpc.NewServer(options...)
				}
				return sdk.GRPCServerFactoryWithLogger(log, options)
			},
			Test: &plugin.ServeTestConfig{Context: ctx, ReattachConfigCh: addr},
		})
	}()
	retire := func() { cancel(); awaitSignal(t, done, "go-plugin Serve exit") }
	var rpc *plugin.GRPCClient
	t.Cleanup(func() {
		if rpc != nil {
			defer func() { _ = rpc.Close() }()
		}
		retire()
	})
	reattach := awaitValue(t, addr, "go-plugin reattach address")
	reattach.ReattachFunc = func() (runner.AttachedRunner, error) { return brokerProcess{cancel, done}, nil }
	host := cfg.hostPlugin
	if host == nil {
		host = &Plugin{}
	}
	dial := sdk.GRPCDialOptionsWithLogger(log)
	if cfg.dialOptions == nil {
		dial = append(dial, host.GRPCDialOption())
	} else {
		dial = append(dial, cfg.dialOptions(host)...)
	}
	driver := plugin.NewClient(&plugin.ClientConfig{Plugins: plugin.PluginSet{PluginID: host},
		Reattach: reattach, AllowedProtocols: []plugin.Protocol{plugin.ProtocolGRPC}, TLSConfig: hostTLS,
		GRPCDialOptions: dial, Logger: hclog.NewNullLogger()})
	protocolClient, err := driver.Client()
	require.NoError(t, err)
	var ok bool
	rpc, ok = protocolClient.(*plugin.GRPCClient)
	require.True(t, ok, "expected gRPC protocol client, got %T", protocolClient)
	v, err := rpc.Dispense(PluginID)
	require.NoError(t, err)
	client, ok := v.(*PluginClient)
	require.True(t, ok, "expected credential plugin client, got %T", v)
	client.clock = clock
	return &brokerFixture{
		wireFixture: wireFixture{client: client, conn: rpc.Conn, wire: pb.NewCredentialPluginClient(rpc.Conn)},
		manager:     m, address: reattach.Addr, hostTLS: hostTLS, pluginTLS: pluginTLS, retire: retire}
}

func dialFixtureAddress(t *testing.T, addr net.Addr, cfg *tls.Config) *grpc.ClientConn {
	t.Helper()
	conn, err := grpc.NewClient("passthrough:///"+fixtureOwner, grpc.WithTransportCredentials(credentials.NewTLS(cfg)),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, addr.Network(), addr.String())
		}))
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}
