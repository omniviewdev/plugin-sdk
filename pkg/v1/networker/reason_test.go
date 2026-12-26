package networker_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/networker"
	networkerpb "github.com/omniviewdev/plugin-sdk/proto/v1/networker"
)

func passed(t *testing.T, session *networker.PortForwardSession) *networker.PortForwardSession {
	t.Helper()
	frame, err := session.ToProto()
	require.NoError(t, err)
	encoded, err := proto.Marshal(frame)
	require.NoError(t, err)
	var received networkerpb.PortForwardSession
	require.NoError(t, proto.Unmarshal(encoded, &received))
	decoded, err := networker.NewPortForwardSessionFromProto(&received)
	require.NoError(t, err)
	return decoded
}

func TestAReasonCrossesTheWire(t *testing.T) {
	for _, code := range []networker.ReasonCode{
		networker.ReasonUnspecified, networker.ReasonTargetDeleted, networker.ReasonTargetFinished,
		networker.ReasonTargetNotRunning,
		networker.ReasonPortRemoved, networker.ReasonLoginFailed, networker.ReasonLoginPending,
		networker.ReasonAccessDenied,
		networker.ReasonUnreachable, networker.ReasonTunnelLost,
	} {
		session := sessionStating("")
		session.Reconnecting = true
		session.Reason = networker.Reason{Code: code, Text: "Some words"}
		got := passed(t, session)
		require.True(t, got.Reconnecting)
		require.Equal(t, session.Reason, got.Reason)
		require.Equal(t, networker.SessionStateActive, got.State, "an earlier host refuses any state that it does not know")
	}
}

func TestACodeThatIsNotKnownIsUnspecified(t *testing.T) {
	got, err := networker.NewPortForwardSessionFromProto(&networkerpb.PortForwardSession{
		Reason: &networkerpb.PortForwardReason{Code: 99, Text: "Some words"},
	})
	require.NoError(t, err)
	require.Equal(t, networker.Reason{Text: "Some words"}, got.Reason)
}

func TestASessionThatSaysNothingMoreIsWrittenAsBefore(t *testing.T) {
	frame, err := sessionStating("").ToProto()
	require.NoError(t, err)
	require.Nil(t, frame.GetReason())
	data, err := json.Marshal(sessionStating(""))
	require.NoError(t, err)
	require.NotContains(t, string(data), "reason")
	require.NotContains(t, string(data), "reconnecting")
}

// The published v0.73.0 refuses a whole answer with a field that it does not know.
// It announces nothing, as the plain client here.
func TestOnlyACallerThatAnnouncesItGetsTheProgress(t *testing.T) {
	manager, id, updates, _ := started(t)
	updates <- networker.ForwarderUpdate{Reconnecting: true, Reason: networker.Reason{Code: networker.ReasonTunnelLost}}
	eventually(t, manager, id, func(s *networker.PortForwardSession) bool { return s.Reconnecting })
	listener := bufconn.Listen(1 << 20)
	server := grpc.NewServer()
	require.NoError(t, (&networker.Plugin{Impl: manager}).GRPCServer(nil, server))
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(server.Stop)
	connection, err := grpc.NewClient("passthrough:///progress",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return listener.Dial() }))
	require.NoError(t, err)
	t.Cleanup(func() { _ = connection.Close() })

	plain := networkerpb.NewNetworkerPluginClient(connection)
	byID := &networkerpb.PortForwardSessionByIdRequest{Id: id}
	list, err := plain.ListPortForwardSessions(t.Context(), &emptypb.Empty{})
	require.NoError(t, err)
	found, err := plain.FindPortForwardSessions(t.Context(), &networkerpb.FindPortForwardSessionRequest{})
	require.NoError(t, err)
	one, err := plain.GetPortForwardSession(t.Context(), byID)
	require.NoError(t, err)
	for _, session := range append(append(list.GetSessions(), found.GetSessions()...), one.GetSession()) {
		require.Equal(t, id, session.GetId())
		require.False(t, session.GetReconnecting())
		require.Nil(t, session.GetReason())
	}

	raw, err := (&networker.Plugin{}).GRPCClient(t.Context(), nil, connection)
	require.NoError(t, err)
	client, ok := raw.(*networker.PluginClient)
	require.True(t, ok)
	sessions, err := client.ListPortForwardSessions(&types.PluginContext{Context: t.Context()})
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.True(t, sessions[0].Reconnecting)
	require.Equal(t, networker.ReasonTunnelLost, sessions[0].Reason.Code)
}

// started is a session whose forwarder the test drives.
func started(t *testing.T) (*networker.Manager, string, chan networker.ForwarderUpdate, chan error) {
	t.Helper()
	updates, errs := make(chan networker.ForwarderUpdate), make(chan error, 1)
	ready := make(chan struct{})
	close(ready)
	forward := func(
		context.Context, *types.PluginContext, networker.StaticPortForwardHandlerOpts,
	) (*networker.ForwarderResult, error) {
		return &networker.ForwarderResult{Ready: ready, ErrCh: errs, Updates: updates}, nil
	}
	manager := networker.NewManager(networker.ManagerConfig{}, networker.PluginOpts{
		StaticForwarders: map[string]networker.StaticForwarder{"there": networker.StaticForwarderFunc(forward)},
	})
	t.Cleanup(manager.StopAll)
	pctx := &types.PluginContext{Context: context.Background()}
	session, err := manager.StartPortForwardSession(pctx, networker.PortForwardSessionOptions{
		Protocol:       networker.PortForwardProtocolTCP,
		ConnectionType: networker.PortForwardConnectionTypeStatic,
		Connection:     networker.PortForwardStaticConnection{Address: "there"},
		RemotePort:     80,
	})
	require.NoError(t, err)
	return manager, session.ID, updates, errs
}

func failed(s *networker.PortForwardSession) bool { return s.State == networker.SessionStateFailed }

func eventually(
	t *testing.T, manager *networker.Manager, id string, holds func(*networker.PortForwardSession) bool,
) *networker.PortForwardSession {
	t.Helper()
	var session *networker.PortForwardSession
	require.Eventually(t, func() bool {
		var err error
		session, err = manager.GetPortForwardSession(nil, id)
		return err == nil && holds(session)
	}, 2*time.Second, time.Millisecond)
	return session
}

func TestASessionSaysThatItLooksForItsTunnel(t *testing.T) {
	manager, id, updates, _ := started(t)
	reason := networker.Reason{Code: networker.ReasonUnreachable, Text: "Cluster not reachable"}
	updates <- networker.ForwarderUpdate{Reconnecting: true, Reason: reason}
	session := eventually(t, manager, id, func(s *networker.PortForwardSession) bool { return s.Reconnecting })
	require.Equal(t, reason, session.Reason)
	require.Equal(t, networker.SessionStateActive, session.State)
	updates <- networker.ForwarderUpdate{}
	session = eventually(t, manager, id, func(s *networker.PortForwardSession) bool { return !s.Reconnecting })
	require.Zero(t, session.Reason)
}

func TestAnEndSaysWhy(t *testing.T) {
	type reason = networker.Reason
	deleted := reason{Code: networker.ReasonTargetDeleted, Text: "Workload deleted"}
	pending := reason{Code: networker.ReasonLoginPending, Text: "Logging in"}
	raw := errors.New("GET https://10.0.0.1/api: 404")
	long := reason{Code: networker.ReasonTunnelLost, Text: strings.Repeat("x", 81)}
	for name, c := range map[string]struct {
		err  error
		want reason
	}{
		"with a reason":          {&networker.EndError{Reason: deleted, Err: raw}, deleted},
		"wrapped":                {errors.Join(raw, &networker.EndError{Reason: deleted}), deleted},
		"without one":            {raw, reason{}},
		"with a code of its own": {&networker.EndError{Reason: reason{Code: "MINE", Text: "Mine"}}, reason{Text: "Mine"}},
		"with a text too long":   {&networker.EndError{Reason: long}, reason{Code: networker.ReasonTunnelLost}},
		"turning the line":       {&networker.EndError{Reason: reason{Text: "a\u202eb"}}, reason{}},
		"still logging in":       {&networker.EndError{Reason: pending}, reason{Text: "Logging in"}},
		"with bytes":             {&networker.EndError{Reason: reason{Text: "a\xff"}}, reason{}},
	} {
		t.Run(name, func(t *testing.T) {
			manager, id, updates, errs := started(t)
			updates <- networker.ForwarderUpdate{Reconnecting: true, Reason: networker.Reason{Code: networker.ReasonTunnelLost}}
			errs <- c.err
			session := eventually(t, manager, id, failed)
			require.Equal(t, c.want, session.Reason, "of the end, and not of the time before it")
			require.False(t, session.Reconnecting)
			passed(t, session)
		})
	}
}

func TestAForwarderMayStopItsUpdates(t *testing.T) {
	manager, id, updates, errs := started(t)
	close(updates)
	errs <- &networker.EndError{Reason: networker.Reason{Code: networker.ReasonTunnelLost}}
	session := eventually(t, manager, id, failed)
	require.Equal(t, networker.ReasonTunnelLost, session.Reason.Code)
}

// tunnel is a manager with one forwarder that ends in result.
func tunnel(t *testing.T, result networker.ForwarderResult) (*networker.Manager, networker.PortForwardSessionOptions) {
	t.Helper()
	forward := func(
		context.Context, *types.PluginContext, networker.StaticPortForwardHandlerOpts,
	) (*networker.ForwarderResult, error) {
		return &result, nil
	}
	manager := networker.NewManager(networker.ManagerConfig{}, networker.PluginOpts{
		StaticForwarders: map[string]networker.StaticForwarder{"there": networker.StaticForwarderFunc(forward)},
	})
	t.Cleanup(manager.StopAll)
	return manager, networker.PortForwardSessionOptions{
		Protocol:       networker.PortForwardProtocolTCP,
		ConnectionType: networker.PortForwardConnectionTypeStatic,
		Connection:     networker.PortForwardStaticConnection{Address: "there"},
		RemotePort:     80,
	}
}

func TestAnUpdateBeforeTheTunnelStandsIsTaken(t *testing.T) {
	type update = networker.ForwarderUpdate
	lost := update{Reconnecting: true, Reason: networker.Reason{Code: networker.ReasonTunnelLost}}
	for name, c := range map[string]struct {
		sent   []update
		closes bool
		want   update
	}{
		"the last one counts":   {[]update{{Reconnecting: true}, lost}, false, lost},
		"it found its tunnel":   {[]update{lost, {}}, false, update{}},
		"and it sends no more":  {[]update{lost}, true, lost},
		"a text that cannot be": {[]update{{Reason: networker.Reason{Text: "a\n"}}}, false, update{}},
	} {
		t.Run(name, func(t *testing.T) {
			ready, updates := make(chan struct{}), make(chan networker.ForwarderUpdate)
			manager, options := tunnel(t, networker.ForwarderResult{
				Ready: ready, ErrCh: make(chan error), Updates: updates,
			})
			ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
			defer cancel()
			go func() {
				for _, one := range c.sent {
					select {
					case updates <- one:
					case <-ctx.Done():
						return
					}
				}
				if c.closes {
					close(updates)
				}
				close(ready)
			}()
			session, err := manager.StartPortForwardSession(&types.PluginContext{Context: ctx}, options)
			require.NoError(t, err)
			require.Equal(t, c.want, update{Reconnecting: session.Reconnecting, Reason: session.Reason})
		})
	}
}

func TestAnEndErrorThatIsNilEndsTheSessionAlone(t *testing.T) {
	manager, id, _, errs := started(t)
	var end *networker.EndError
	errs <- end
	require.Zero(t, eventually(t, manager, id, failed).Reason)
}

// A plugin that does not use the manager of this SDK may send anything.
func TestATextThatCannotBeStatedIsNotRead(t *testing.T) {
	for _, text := range []string{"a\nb", "a\u202eb", strings.Repeat("x", 81)} {
		got, err := networker.NewPortForwardSessionFromProto(&networkerpb.PortForwardSession{
			Reason: &networkerpb.PortForwardReason{Code: networkerpb.PortForwardReason_CODE_LOGIN_FAILED, Text: text},
		})
		require.NoError(t, err)
		require.Equal(t, networker.Reason{Code: networker.ReasonLoginFailed}, got.Reason)
	}
}
