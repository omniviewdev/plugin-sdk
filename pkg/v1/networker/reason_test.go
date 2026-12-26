package networker_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/log/logtest"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/networker"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/networker/networktest"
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

// reasons are all that a session can say.
func reasons() []networker.Reason {
	return []networker.Reason{
		networker.ReasonTargetDeleted, networker.ReasonTargetFinished, networker.ReasonTargetNotRunning,
		networker.ReasonTargetScaledToZero, networker.ReasonTargetStarting, networker.ReasonPortRemoved,
		networker.ReasonLoginFailed, networker.ReasonLoginPending, networker.ReasonAccessDenied,
		networker.ReasonUnreachable, networker.ReasonTunnelLost,
	}
}

func TestEachReasonCrossesTheWire(t *testing.T) {
	require.Len(t, networkerpb.PortForwardReason_name, len(reasons())+1, "with the one that says nothing")
	for _, reason := range append(reasons(), networker.ReasonUnspecified) {
		session := sessionStating("")
		session.Reconnecting, session.Reason = true, reason
		got := passed(t, session)
		require.True(t, got.Reconnecting)
		require.Equal(t, reason, got.Reason)
		require.Equal(t, networker.SessionStateActive, got.State, "an earlier host refuses any state that it does not know")
	}
}

func TestAReasonThatIsNotKnownIsUnspecified(t *testing.T) {
	got, err := networker.NewPortForwardSessionFromProto(&networkerpb.PortForwardSession{Reconnecting: true, Reason: 99})
	require.NoError(t, err)
	require.True(t, got.Reconnecting)
	require.Empty(t, got.Reason)
}

// A reason is a string for Go. What a plugin puts there and is none, as what its login says, goes nowhere: not to the
// host, not to the log.
func TestWordsOfAPluginAreNoReason(t *testing.T) {
	const words = "Open https://login.test/device and enter WDJB-MJHT"
	manager, id, updates, errs := started(t)
	updates <- networker.ForwarderUpdate{Reconnecting: true, Reason: words}
	looking := func(s *networker.PortForwardSession) bool { return s.Reconnecting }
	require.Empty(t, eventually(t, manager, id, looking).Reason)
	errs <- &networker.EndError{Reason: words}
	require.Empty(t, eventually(t, manager, id, failed).Reason)

	own := sessionStating("")
	own.State, own.Reason = networker.SessionStateFailed, words+"\xff"
	frame, err := own.ToProto()
	require.NoError(t, err, "a provider of its own never fails the list with it")
	encoded, err := proto.Marshal(frame)
	require.NoError(t, err)
	require.NotContains(t, string(encoded), "WDJB")
}

// How a session stands is one rule: it looks for its tunnel only while it is active, and has a reason only while it
// does or when it failed. What is awaited is no reason of an end.
func TestASessionSaysOnlyWhatItsStateAllows(t *testing.T) {
	const none = networker.ReasonUnspecified
	lost, login, starting := networker.ReasonTunnelLost, networker.ReasonLoginPending, networker.ReasonTargetStarting
	for name, c := range map[string]struct {
		state        networker.SessionState
		reason, want networker.Reason
		reconnecting bool
		looks        bool
	}{
		"active and looking":     {networker.SessionStateActive, login, login, true, true},
		"active":                 {networker.SessionStateActive, login, none, false, false},
		"active after a loss":    {networker.SessionStateActive, lost, none, false, false},
		"paused":                 {networker.SessionStatePaused, lost, none, true, false},
		"stopped":                {networker.SessionStateStopped, lost, none, true, false},
		"a state of its own":     {"MINE", lost, none, true, false},
		"failed":                 {networker.SessionStateFailed, lost, lost, true, false},
		"failed at a login":      {networker.SessionStateFailed, login, none, false, false},
		"failed before it began": {networker.SessionStateFailed, starting, none, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			session := sessionStating("")
			session.State, session.Reconnecting, session.Reason = c.state, c.reconnecting, c.reason
			frame, err := session.ToProto()
			require.NoError(t, err)
			require.Equal(t, c.looks, frame.GetReconnecting(), "sent")
			require.Equal(t, c.want == none, frame.GetReason() == 0, "sent")

			// What a plugin on another SDK could send.
			frame.Reconnecting = c.reconnecting
			frame.Reason = networkerpb.PortForwardReason(
				networkerpb.PortForwardReason_value["PORT_FORWARD_REASON_"+string(c.reason)])
			got, err := networker.NewPortForwardSessionFromProto(frame)
			require.NoError(t, err)
			require.Equal(t, c.looks, got.Reconnecting, "read")
			require.Equal(t, c.want, got.Reason, "read")
			require.Equal(t, c.reason, session.Reason, "the session of the caller is not changed")
		})
	}
	manager, id, updates, _ := started(t)
	updates <- networker.ForwarderUpdate{Reconnecting: true}
	updates <- networker.ForwarderUpdate{Reason: lost}
	stands := func(s *networker.PortForwardSession) bool { return !s.Reconnecting }
	require.Empty(t, eventually(t, manager, id, stands).Reason)
}

func TestASessionThatSaysNothingMoreIsWrittenAsBefore(t *testing.T) {
	frame, err := sessionStating("").ToProto()
	require.NoError(t, err)
	require.Zero(t, frame.GetReason())
	data, err := json.Marshal(sessionStating(""))
	require.NoError(t, err)
	require.NotContains(t, string(data), "reason")
	require.NotContains(t, string(data), "reconnecting")
}

// The published v0.73.0 refuses a whole answer with a field that it does not know.
// It announces nothing, as the plain client here.
func TestOnlyACallerThatAnnouncesItGetsTheProgress(t *testing.T) {
	manager, id, updates, _ := started(t)
	updates <- networker.ForwarderUpdate{Reconnecting: true, Reason: networker.ReasonTunnelLost}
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
		require.Zero(t, session.GetReason())
	}

	raw, err := (&networker.Plugin{}).GRPCClient(t.Context(), nil, connection)
	require.NoError(t, err)
	client, ok := raw.(*networker.PluginClient)
	require.True(t, ok)
	sessions, err := client.ListPortForwardSessions(&types.PluginContext{Context: t.Context()})
	require.NoError(t, err)
	require.Len(t, sessions, 1)
	require.True(t, sessions[0].Reconnecting)
	require.Equal(t, networker.ReasonTunnelLost, sessions[0].Reason)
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
	const reason = networker.ReasonUnreachable
	updates <- networker.ForwarderUpdate{Reconnecting: true, Reason: reason}
	session := eventually(t, manager, id, func(s *networker.PortForwardSession) bool { return s.Reconnecting })
	require.Equal(t, reason, session.Reason)
	require.Equal(t, networker.SessionStateActive, session.State)
	updates <- networker.ForwarderUpdate{}
	session = eventually(t, manager, id, func(s *networker.PortForwardSession) bool { return !s.Reconnecting })
	require.Zero(t, session.Reason)
}

func TestAnEndSaysWhy(t *testing.T) {
	deleted, raw := networker.ReasonTargetDeleted, errors.New("GET https://10.0.0.1/api: 404")
	for name, c := range map[string]struct {
		err  error
		want networker.Reason
	}{
		"with a reason": {&networker.EndError{Reason: deleted, Err: raw}, deleted},
		"wrapped":       {errors.Join(raw, &networker.EndError{Reason: deleted}), deleted},
		"without one":   {raw, networker.ReasonUnspecified},
	} {
		t.Run(name, func(t *testing.T) {
			manager, id, updates, errs := started(t)
			updates <- networker.ForwarderUpdate{Reconnecting: true, Reason: networker.ReasonTunnelLost}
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
	errs <- &networker.EndError{Reason: networker.ReasonTunnelLost}
	session := eventually(t, manager, id, failed)
	require.Equal(t, networker.ReasonTunnelLost, session.Reason)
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
	lost := update{Reconnecting: true, Reason: networker.ReasonTunnelLost}
	for name, c := range map[string]struct {
		sent   []update
		closes bool
		want   update
	}{
		"the last one counts":  {[]update{{Reconnecting: true}, lost}, false, lost},
		"it found its tunnel":  {[]update{lost, {}}, false, update{}},
		"and it sends no more": {[]update{lost}, true, lost},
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

// loginWords are what the program that signs a person in could print into an error. Made up.
const loginWords = "getting credentials: open https://login.test/device code WDJB-MJHT"

// saysNothing is a provider that fails every call with what a login printed.
type saysNothing struct{ networker.Provider }

func (saysNothing) GetSupportedPortForwardTargets(*types.PluginContext) ([]string, error) {
	return nil, errors.New(loginWords)
}

func (saysNothing) GetPortForwardSession(*types.PluginContext, string) (*networker.PortForwardSession, error) {
	return nil, fmt.Errorf("%w: %s", networker.NewSessionNotFoundError("one"), loginWords)
}

func (saysNothing) ListPortForwardSessions(*types.PluginContext) ([]*networker.PortForwardSession, error) {
	return nil, status.Error(codes.Unavailable, loginWords)
}

func (saysNothing) FindPortForwardSessions(
	*types.PluginContext, networker.FindPortForwardSessionRequest,
) ([]*networker.PortForwardSession, error) {
	return nil, context.DeadlineExceeded
}

func (saysNothing) StartPortForwardSession(
	*types.PluginContext, networker.PortForwardSessionOptions,
) (*networker.PortForwardSession, error) {
	return nil, networker.NewForwarderFailedError("thing", errors.New(loginWords))
}

func (saysNothing) ClosePortForwardSession(*types.PluginContext, string) (*networker.PortForwardSession, error) {
	return nil, errors.New(loginWords)
}

// The text of an error stays in the plugin: a host keeps the code of the status, and nothing that a login printed.
func TestNoCallAnswersWithTheTextOfAnError(t *testing.T) {
	server := &networker.PluginServer{Impl: saysNothing{}}
	ctx := types.WithPluginContext(t.Context(), &types.PluginContext{Context: t.Context()})
	static, optionsErr := (&networker.PortForwardSessionOptions{
		Protocol: networker.PortForwardProtocolTCP, ConnectionType: networker.PortForwardConnectionTypeStatic,
		Connection: networker.PortForwardStaticConnection{Address: "there"}, RemotePort: 80,
	}).ToProto()
	require.NoError(t, optionsErr)
	byID := &networkerpb.PortForwardSessionByIdRequest{Id: "one"}
	for name, c := range map[string]struct {
		call func() error
		want codes.Code
	}{
		"targets": {func() error { _, err := server.GetSupportedPortForwardTargets(ctx, nil); return err }, codes.Internal},
		"get":     {func() error { _, err := server.GetPortForwardSession(ctx, byID); return err }, codes.NotFound},
		"list":    {func() error { _, err := server.ListPortForwardSessions(ctx, nil); return err }, codes.Unavailable},
		"find": {func() error {
			_, err := server.FindPortForwardSessions(ctx, &networkerpb.FindPortForwardSessionRequest{})
			return err
		}, codes.DeadlineExceeded},
		"start": {func() error { _, err := server.StartPortForwardSession(ctx, static); return err }, codes.Internal},
		"close": {func() error { _, err := server.ClosePortForwardSession(ctx, byID); return err }, codes.Internal},
	} {
		t.Run(name, func(t *testing.T) {
			got := status.Convert(c.call())
			require.Equal(t, c.want, got.Code())
			require.Equal(t, "port forward request failed", got.Message())
			require.Empty(t, got.Details())
		})
	}
}

func TestAForwarderNamesItsSessionWithAnIDAlone(t *testing.T) {
	ready := make(chan struct{})
	close(ready)
	for stated, taken := range map[string]bool{
		"forward-7": true, strings.Repeat("a", 64): true,
		strings.Repeat("a", 65): false, "enter WDJB-MJHT": false, "https://login.test": false, "a_b": false, "a\n": false,
	} {
		manager, options := tunnel(t, networker.ForwarderResult{SessionID: stated, Ready: ready, ErrCh: make(chan error)})
		session, err := manager.StartPortForwardSession(&types.PluginContext{Context: t.Context()}, options)
		require.NoError(t, err)
		require.Equal(t, taken, session.ID == stated, stated)
		require.NotEmpty(t, session.ID)
	}
}

// The log of a plugin has the type and the class of an end, and the host's has the class of a refusal.
func TestNoLogHasTheTextOfAnError(t *testing.T) {
	sink := &logtest.RecordingSink{}
	h := networktest.Mount(t,
		networktest.WithLogger(logging.New(logging.Config{
			Backend: logging.NewSinkBackend(sink), Level: logging.NewLevelController(logging.LevelDebug),
		})),
		networktest.WithStaticForwarder("fixture", networker.StaticForwarderFunc(func(
			context.Context, *types.PluginContext, networker.StaticPortForwardHandlerOpts,
		) (*networker.ForwarderResult, error) {
			ready, errs := make(chan struct{}), make(chan error, 1)
			close(ready)
			errs <- &networker.EndError{Reason: loginWords, Err: errors.New(loginWords)}
			return &networker.ForwarderResult{Ready: ready, ErrCh: errs, SessionID: loginWords}, nil
		})),
	)
	_, err := h.StartSession(networker.PortForwardSessionOptions{
		ConnectionType: networker.PortForwardConnectionTypeStatic,
		Connection:     networker.PortForwardStaticConnection{Address: "fixture"},
		RemotePort:     8080, Protocol: networker.PortForwardProtocolTCP,
	})
	require.NoError(t, err)
	logged := func() string { return fmt.Sprintf("%+v", sink.Records()) }
	require.Eventually(t, func() bool { return strings.Contains(logged(), "port forward session failed") },
		2*time.Second, time.Millisecond)
	require.Contains(t, logged(), "EndError")
	require.NotContains(t, logged(), "WDJB")
}
