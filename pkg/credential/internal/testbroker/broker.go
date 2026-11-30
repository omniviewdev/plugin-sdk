// Package testbroker runs real go-plugin transports in-process for credential tests.
// It supplies sockets and process lifetime, never an agreement or a bound credential.
package testbroker

import (
	"context"
	"crypto/tls"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/hashicorp/go-hclog"
	"github.com/hashicorp/go-plugin"
	"github.com/hashicorp/go-plugin/runner"
	"google.golang.org/grpc"
)

const watchdog = 10 * time.Second

// Config describes both ends of a real go-plugin connection. Negative tests can
// substitute a peer, but cannot skip authentication or admission in the other peer.
type Config struct {
	Name      string
	Server    plugin.Plugin
	Client    plugin.Plugin
	PluginTLS *tls.Config
	HostTLS   *tls.Config
	NewServer func([]grpc.ServerOption) *grpc.Server
	Dial      []grpc.DialOption
}

// Pair owns an in-process Serve loop and its reattached client.
type Pair struct {
	RPC        *plugin.GRPCClient
	Address    net.Addr
	StopServer func()
	Close      func()
}

// Open waits for the published address rather than guessing a port or sleeping.
// Cleanup joins Serve, the reattach runner and the host's go-plugin client workers.
func Open(t testing.TB, cfg Config) *Pair {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	exited := make(chan struct{})
	addresses := make(chan *plugin.ReattachConfig, 1)
	go func() {
		defer close(exited)
		if closer, ok := cfg.Server.(interface{ Close() error }); ok {
			defer func() { _ = closer.Close() }()
		}
		plugin.Serve(&plugin.ServeConfig{
			Plugins:     plugin.PluginSet{cfg.Name: cfg.Server},
			TLSProvider: func() (*tls.Config, error) { return cfg.PluginTLS, nil },
			GRPCServer:  cfg.NewServer, Logger: hclog.NewNullLogger(),
			Test: &plugin.ServeTestConfig{Context: ctx, ReattachConfigCh: addresses},
		})
	}()
	pair := &Pair{StopServer: func() {
		cancel()
		select {
		case <-exited:
		case <-time.After(watchdog):
			t.Error("timed out waiting for credential plugin Serve exit")
		}
	}}
	var driver *plugin.Client
	pair.Close = sync.OnceFunc(func() {
		pair.StopServer()
		if driver != nil {
			driver.Kill()
		}
	})
	t.Cleanup(pair.Close)
	var address *plugin.ReattachConfig
	select {
	case address = <-addresses:
	case <-exited:
		t.Fatal("credential plugin exited before publishing its address")
	case <-time.After(watchdog):
		t.Fatal("timed out waiting for credential plugin reattach address")
	}
	address.ReattachFunc = func() (runner.AttachedRunner, error) { return process{cancel, exited}, nil }
	// Ordinary test-mode reattach deliberately skips installing its runner;
	// Client.Kill would then return without closing the broker or joining it.
	// Our runner owns only this Serve loop and never signals a process/PID.
	address.Test = false
	driver = plugin.NewClient(&plugin.ClientConfig{
		Plugins: plugin.PluginSet{cfg.Name: cfg.Client}, Reattach: address,
		AllowedProtocols: []plugin.Protocol{plugin.ProtocolGRPC},
		TLSConfig:        cfg.HostTLS, GRPCDialOptions: cfg.Dial, StartTimeout: watchdog, Logger: hclog.NewNullLogger(),
	})
	rpc, err := driver.Client()
	if err != nil {
		t.Fatal("could not connect to the credential test plugin")
	}
	var ok bool
	pair.RPC, ok = rpc.(*plugin.GRPCClient)
	if !ok {
		t.Fatal("credential test plugin did not negotiate gRPC")
	}
	pair.Address = address.Addr
	return pair
}

// A test-mode server shares the test process's PID. The normal OS reattach
// runner would wait for the test binary to exit, not for the Serve loop.
type process struct {
	cancel context.CancelFunc
	exited <-chan struct{}
}

func (p process) Wait(ctx context.Context) error {
	select {
	case <-p.exited:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p process) Kill(context.Context) error                        { p.cancel(); return nil }
func (process) ID() string                                          { return "credential-test" }
func (process) PluginToHost(n, addr string) (string, string, error) { return n, addr, nil }
func (process) HostToPlugin(n, addr string) (string, string, error) { return n, addr, nil }
