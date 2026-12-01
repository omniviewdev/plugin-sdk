package settings_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
	"google.golang.org/protobuf/types/known/anypb"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/log/logtest"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/settings"
	settingspb "github.com/omniviewdev/plugin-sdk/proto/v1/settings"
	base "github.com/omniviewdev/plugin-sdk/settings"
	"github.com/omniviewdev/plugin-sdk/settings/settingstest"
)

// overridable is a plugin provider with three settings that connections may override and one they may not.
func overridable() base.Provider {
	return base.NewProvider(base.ProviderOpts{PluginID: "fixture", PluginSettings: []base.Category{{
		ID: "plugin", Settings: map[string]base.Setting{
			"image": {ID: "image", Type: base.Text, Default: "base", ConnectionOverridable: true},
			"count": {ID: "count", Type: base.Integer, Default: 1, ConnectionOverridable: true},
			"ratio": {ID: "ratio", Type: base.Float, Default: 0.5, ConnectionOverridable: true},
			"plain": {ID: "plain", Type: base.Text, Default: "x"},
		},
	}}})
}

func image(p base.Provider, conn string) string {
	value, _ := base.ForConnection(p, conn).GetString("image")
	return value
}

func TestCommitOverridesReplacesTheTableAfterPersistence(t *testing.T) {
	provider := overridable()
	client, _ := commitClient(t, &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(provider)})
	early := base.ForConnection(provider, "c1") // taken before any table exists
	var persisted base.Overrides
	table := base.Overrides{"c1": {"image": "a", "count": 7}, "c2": {"image": "b"}}
	result, err := client.CommitOverrides(t.Context(), table, func(echo base.Overrides) error {
		persisted = echo
		require.Equal(t, "base", image(provider, "c1"), "nothing is published while the host persists")
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, base.CommitResult{Committed: true, Applied: true}, result)
	require.Equal(t, base.Overrides{"c1": {"image": "a", "count": json.Number("7")}, "c2": {"image": "b"}}, persisted)
	value, err := early.GetString("image")
	require.NoError(t, err)
	require.Equal(t, "a", value, "a reader taken before the commit reads the new table")

	failure := errors.New("disk unavailable")
	_, err = client.CommitOverrides(t.Context(), base.Overrides{"c1": {"image": "z"}},
		func(base.Overrides) error { return failure })
	require.ErrorIs(t, err, failure)
	require.Never(t, func() bool { return image(provider, "c1") != "a" }, 50*time.Millisecond, 5*time.Millisecond,
		"a failed persist leaves the old table in effect")

	_, err = client.CommitOverrides(t.Context(), base.Overrides{"c2": {"image": "c"}}, nil)
	require.NoError(t, err)
	require.Equal(t, "base", image(provider, "c1"), "the new table replaces the old one")
	require.Equal(t, "c", image(provider, "c2"))
}

func TestTableKeepsAnIntegerExactBeyondTwoToTheFiftyThird(t *testing.T) {
	if strconv.IntSize < 64 {
		t.Skip("an int must hold 2^53+1")
	}
	provider := overridable()
	client, _ := commitClient(t, &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(provider)})
	const beyond = 1<<53 + 1 // a float64 rounds it to 1<<53
	table := base.Overrides{"c1": {"count": int64(beyond), "ratio": 0.25}, "c2": {"count": int64(-beyond)}}
	var persisted base.Overrides
	_, err := client.CommitOverrides(t.Context(), table, func(echo base.Overrides) error { persisted = echo; return nil })
	require.NoError(t, err)
	for conn, want := range map[string]int64{"c1": beyond, "c2": -beyond} {
		count, readErr := base.ForConnection(provider, conn).GetInt("count")
		require.NoError(t, readErr)
		require.Equal(t, want, int64(count), conn)
	}
	ratio, err := base.ForConnection(provider, "c1").GetFloat("ratio")
	require.NoError(t, err)
	require.InDelta(t, 0.25, ratio, 1e-9)
	require.Equal(t, base.Overrides{
		"c1": {"count": json.Number("9007199254740993"), "ratio": json.Number("0.25")},
		"c2": {"count": json.Number("-9007199254740993")},
	}, persisted, "the host persists what the plugin holds, exactly")
}

func TestCommitOverridesRefusesAWholeTableBeforePersisting(t *testing.T) {
	provider := overridable()
	client, _ := commitClient(t, &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(provider)})
	_, err := client.CommitOverrides(t.Context(), base.Overrides{"c1": {"image": "kept"}}, nil)
	require.NoError(t, err)
	tooMany := base.Overrides{}
	for i := range base.MaxOverrideConnections + 1 {
		tooMany[strconv.Itoa(i)] = nil
	}
	for name, table := range map[string]base.Overrides{
		"not overridable": {"c1": {"image": "new"}, "c2": {"plain": "x"}},
		"unknown setting": {"c1": {"image": "new"}, "c2": {"nope": "x"}},
		"wrong type":      {"c1": {"image": "new"}, "c2": {"count": "x"}},
		"empty ID":        {"c1": {"image": "new"}, "": {}},
		"long connection": {"c1": {"image": "new"}, strings.Repeat("c", base.MaxConnectionIDBytes+1): {"image": "x"}},
		"too large":       {"c1": {"image": strings.Repeat("x", base.MaxOverridesBytes)}},
		"too many":        tooMany,
	} {
		t.Run(name, func(t *testing.T) {
			_, commitErr := client.CommitOverrides(t.Context(), table, func(base.Overrides) error {
				t.Error("persisted a refused table")
				return nil
			})
			require.Equal(t, codes.InvalidArgument, status.Code(commitErr))
			require.Equal(t, "kept", image(provider, "c1"), "no entry of a refused table is applied")
		})
	}
}

// oldPlugin is a v0.27.0 plugin: its parser skips field 2 of SettingsValues, so the real server code sees a
// plugin-level proposal without values. The host's acknowledgement is recorded.
type oldPlugin struct {
	settingspb.UnimplementedSettingsPluginServer
	real *settings.SettingsPluginServer
	acks []bool
	done chan struct{}
}

func (o *oldPlugin) CommitSettings(stream settingspb.SettingsPlugin_CommitSettingsServer) error {
	defer close(o.done)
	return o.real.CommitSettings(oldParser{stream, o})
}

type oldParser struct {
	settingspb.SettingsPlugin_CommitSettingsServer
	plugin *oldPlugin
}

func (p oldParser) Recv() (*settingspb.CommitSettingsRequest, error) {
	request, err := p.SettingsPlugin_CommitSettingsServer.Recv()
	if proposal := request.GetProposal(); proposal != nil {
		proposal.Overrides = nil
	} else if err == nil {
		p.plugin.acks = append(p.plugin.acks, request.GetPersisted())
	}
	return request, err
}

func TestOldPluginCannotHoldOverrides(t *testing.T) {
	provider := overridable()
	old := &oldPlugin{
		real: &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(provider)}, done: make(chan struct{}),
	}
	client, _ := commitClient(t, old)
	_, err := client.CommitOverrides(t.Context(), base.Overrides{"c1": {"image": "a"}}, func(base.Overrides) error {
		t.Error("persisted a table the plugin cannot hold")
		return nil
	})
	require.ErrorIs(t, err, settings.ErrOverridesUnsupported)
	select {
	case <-old.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the plugin never saw the commit end")
	}
	require.NotContains(t, old.acks, true, "the plugin is never told to publish; its abort may be lost")
	require.Equal(t, "base", image(provider, "c1"))
}

// oldHostCommit is a plugin-level commit as a v0.27.0 host sends it: its proposal knows field 1 only.
func oldHostCommit(t *testing.T, wire settingspb.SettingsPluginClient, image string) {
	t.Helper()
	value, err := settings.ConvertInterfaceToAny(image)
	require.NoError(t, err)
	stream, err := wire.CommitSettings(t.Context())
	require.NoError(t, err)
	require.NoError(t, stream.Send(&settingspb.CommitSettingsRequest{Phase: &settingspb.CommitSettingsRequest_Proposal{
		Proposal: &settingspb.SettingsValues{Values: map[string]*anypb.Any{"image": value}},
	}}))
	prepared, err := stream.Recv()
	require.NoError(t, err)
	require.Nil(t, prepared.GetPrepared().GetOverrides())
	require.NoError(t, stream.Send(&settingspb.CommitSettingsRequest{
		Phase: &settingspb.CommitSettingsRequest_Persisted{Persisted: true},
	}))
	result, err := stream.Recv()
	require.NoError(t, err)
	require.True(t, result.GetResult().GetApplied())
}

func TestOldHostCommitsPluginLevelValuesAndLeavesTheTableAlone(t *testing.T) {
	provider := overridable()
	client, wire := commitClient(t, &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(provider)})
	oldHostCommit(t, wire, "plugin")
	require.Equal(t, "plugin", image(provider, "c1"), "no table was sent: connections read the plugin-level value")
	_, err := client.CommitOverrides(t.Context(), base.Overrides{"c1": {"image": "a"}}, nil)
	require.NoError(t, err)
	oldHostCommit(t, wire, "plugin 2")
	require.Equal(t, "a", image(provider, "c1"), "a plugin-level commit never touches the table")
	require.Equal(t, "plugin 2", image(provider, "c2"))
}

func TestServerRefusesTablesItCannotCommit(t *testing.T) {
	provider := overridable()
	wrapper := settings.NewProviderWrapper(provider)
	value, err := settings.ConvertInterfaceToAny("new")
	require.NoError(t, err)
	_, wire := commitClient(t, &settings.SettingsPluginServer{Impl: wrapper})
	stream, err := wire.CommitSettings(t.Context())
	require.NoError(t, err)
	both := &settingspb.SettingsValues{
		Values: map[string]*anypb.Any{"image": value}, Overrides: &settingspb.ConnectionOverrides{},
	}
	require.NoError(t, stream.Send(&settingspb.CommitSettingsRequest{
		Phase: &settingspb.CommitSettingsRequest_Proposal{Proposal: both},
	}))
	_, err = stream.Recv()
	require.Equal(t, codes.InvalidArgument, status.Code(err), "values and a table in one proposal")
	require.Equal(t, "base", image(provider, "c1"))

	for name, impl := range map[string]settings.Provider{
		"no commit method":   struct{ settings.Provider }{wrapper},
		"base without table": settings.NewProviderWrapper(&settingstest.StubProvider{}),
	} {
		client, _ := commitClient(t, &settings.SettingsPluginServer{Impl: impl})
		_, err = client.CommitOverrides(t.Context(), base.Overrides{}, func(base.Overrides) error {
			t.Error("persisted for a plugin that cannot hold a table")
			return nil
		})
		require.ErrorIs(t, err, settings.ErrOverridesUnsupported, name)
	}
}

func TestTableFieldIsUnknownToV027Parsers(t *testing.T) {
	file := protodesc.ToFileDescriptorProto(settingspb.File_proto_v1_settings_settings_proto)
	for _, message := range file.GetMessageType() {
		if message.GetName() == "SettingsValues" {
			message.Field = slices.DeleteFunc(message.GetField(), func(f *descriptorpb.FieldDescriptorProto) bool {
				return f.GetNumber() == 2
			})
		}
	}
	desc, err := protodesc.NewFile(file, protoregistry.GlobalFiles)
	require.NoError(t, err)
	value, err := settings.ConvertInterfaceToAny("a")
	require.NoError(t, err)
	wire, err := proto.Marshal(&settingspb.SettingsValues{Overrides: &settingspb.ConnectionOverrides{
		Connections: map[string]*settingspb.OverrideValues{"c1": {Values: map[string]*anypb.Any{"image": value}}},
	}})
	require.NoError(t, err)
	old := dynamicpb.NewMessage(desc.Messages().ByName("SettingsValues"))
	require.NoError(t, proto.Unmarshal(wire, old))
	require.Zero(t, old.Get(old.Descriptor().Fields().ByName("values")).Map().Len())
	require.Equal(t, wire, []byte(old.GetUnknown()), "v0.27.0 keeps the table as unknown field 2 and reads no value")
}

// namedFields lists the fields a refused CommitOverrides names, in the order the plugin named them.
func namedFields(t *testing.T, err error) []string {
	t.Helper()
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	var fields []string
	for _, detail := range status.Convert(err).Details() {
		bad, ok := detail.(*errdetails.BadRequest)
		require.True(t, ok)
		for _, v := range bad.GetFieldViolations() {
			fields = append(fields, v.GetField())
		}
	}
	return fields
}

// dropNamed is what a host does with a refusal: it removes exactly the entries the refusal names.
func dropNamed(table base.Overrides, named []string) {
	for conn, values := range table {
		if slices.Contains(named, base.ConnectionField(conn)) {
			delete(table, conn)
			continue
		}
		for id := range values {
			if slices.Contains(named, base.OverrideField(conn, id)) {
				delete(values, id)
			}
		}
	}
}

func TestRefusedTableNamesItsOffendersAndTheHostDropsExactlyThose(t *testing.T) {
	provider := overridable()
	client, _ := commitClient(t, &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(provider)})
	table := base.Overrides{"c-ok": {"image": "fine", "": "x"}, "": {"image": "x"}}
	want := []string{base.ConnectionField(""), base.OverrideField("c-ok", "")} // offenders are named in sorted order
	for i := range 20 {
		conn := fmt.Sprintf("c%02d", i)
		table[conn] = map[string]any{"plain": "secret-value"}
		want = append(want, base.OverrideField(conn, "plain"))
	}
	for _, round := range []int{16, 6} { // 22 offenders: 16 are named, then the rest once those are dropped
		_, err := client.CommitOverrides(t.Context(), table, func(base.Overrides) error {
			t.Error("persisted a refused table")
			return nil
		})
		named := namedFields(t, err)
		require.Equal(t, want[:round], named)
		require.NotContains(t, err.Error(), "secret-value", "a value is never in the error")
		dropNamed(table, named)
		want = want[round:]
	}
	_, err := client.CommitOverrides(t.Context(), table, nil)
	require.NoError(t, err)
	require.Equal(t, "fine", image(provider, "c-ok"), "the entries it did not name were applied")
}

func TestOverLimitTablesAreRefusedBeforeAnyValueIsDecoded(t *testing.T) {
	_, wire := commitClient(t, &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(overridable())})
	undecodable := &anypb.Any{TypeUrl: "type.googleapis.com/nope", Value: []byte{1}}
	many := map[string]*settingspb.OverrideValues{}
	for i := range base.MaxOverrideConnections + 1 {
		many[strconv.Itoa(i)] = &settingspb.OverrideValues{Values: map[string]*anypb.Any{"image": undecodable}}
	}
	huge := &anypb.Any{TypeUrl: "type.googleapis.com/nope", Value: make([]byte, base.MaxOverridesBytes)}
	for name, tc := range map[string]struct {
		table  map[string]*settingspb.OverrideValues
		reason string
	}{
		"connections": {many, "over the limit of " + strconv.Itoa(base.MaxOverrideConnections)},
		"bytes": {
			map[string]*settingspb.OverrideValues{"c1": {Values: map[string]*anypb.Any{"image": huge}}},
			"over the limit of " + strconv.Itoa(base.MaxOverridesBytes),
		},
	} {
		t.Run(name, func(t *testing.T) {
			stream, err := wire.CommitSettings(t.Context())
			require.NoError(t, err)
			require.NoError(t, stream.Send(&settingspb.CommitSettingsRequest{
				Phase: &settingspb.CommitSettingsRequest_Proposal{Proposal: &settingspb.SettingsValues{
					Overrides: &settingspb.ConnectionOverrides{Connections: tc.table},
				}},
			}))
			_, err = stream.Recv()
			require.Equal(t, codes.InvalidArgument, status.Code(err))
			require.Contains(t, status.Convert(err).Message(), tc.reason)
		})
	}
}

func TestRefusedTableLogsItsConnectionCount(t *testing.T) {
	sink, previous := &logtest.RecordingSink{}, logging.Default()
	logging.SetDefault(logging.New(logging.Config{
		Backend: logging.NewSinkBackend(sink), Level: logging.NewLevelController(logging.LevelDebug),
	}))
	t.Cleanup(func() { logging.SetDefault(previous) })
	client, _ := commitClient(t, &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(overridable())})
	_, err := client.CommitOverrides(t.Context(), base.Overrides{"c1": {"nope": "x"}, "c2": {"nope": "x"}}, nil)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	var logged []map[string]any
	for _, record := range sink.Records() {
		if record.Message == "settings commit rejected" {
			logged = append(logged, record.ToMap())
		}
	}
	require.Len(t, logged, 1)
	require.EqualValues(t, 2, logged[0]["connection_count"])
	require.NotContains(t, logged[0], "value_count")
}

// lossyPlugin runs the real server but loses the host's acknowledgement or the plugin's result.
type lossyPlugin struct {
	settingspb.UnimplementedSettingsPluginServer
	real                *settings.SettingsPluginServer
	loseAck, loseResult bool
}

type lossyStream struct {
	settingspb.SettingsPlugin_CommitSettingsServer
	plugin *lossyPlugin
	recvs  int
}

func (s *lossyStream) Recv() (*settingspb.CommitSettingsRequest, error) {
	request, err := s.SettingsPlugin_CommitSettingsServer.Recv()
	if s.recvs++; s.recvs == 2 && s.plugin.loseAck {
		return nil, status.Error(codes.Unavailable, "ack lost")
	}
	return request, err
}

func (s *lossyStream) Send(r *settingspb.CommitSettingsResponse) error {
	if r.GetResult() != nil && s.plugin.loseResult {
		return status.Error(codes.Unavailable, "result lost")
	}
	return s.SettingsPlugin_CommitSettingsServer.Send(r)
}

func (p *lossyPlugin) CommitSettings(stream settingspb.SettingsPlugin_CommitSettingsServer) error {
	return p.real.CommitSettings(&lossyStream{SettingsPlugin_CommitSettingsServer: stream, plugin: p})
}

// An uncertain commit leaves host and plugin apart only until the host resends the same table.
func TestUncertainTableCommitIsRecoveredByResendingTheSameTable(t *testing.T) {
	for _, lost := range []string{"ack", "result"} {
		t.Run(lost, func(t *testing.T) {
			provider := overridable()
			plugin := &lossyPlugin{real: &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(provider)}}
			client, _ := commitClient(t, plugin)
			_, err := client.CommitOverrides(t.Context(), base.Overrides{"c1": {"image": "T1"}}, nil)
			require.NoError(t, err)
			plugin.loseAck, plugin.loseResult = lost == "ack", lost == "result"
			table := base.Overrides{"c1": {"image": "T2"}}
			result, err := client.CommitOverrides(t.Context(), table, func(base.Overrides) error { return nil })
			require.NoError(t, err)
			require.True(t, result.Committed && result.Uncertain && !result.Applied, "%+v", result)
			plugin.loseAck, plugin.loseResult = false, false
			result, err = client.CommitOverrides(t.Context(), table, func(base.Overrides) error { return nil })
			require.NoError(t, err)
			require.Equal(t, base.CommitResult{Committed: true, Applied: true}, result)
			require.Equal(t, "T2", image(provider, "c1"))
		})
	}
}

// gRPC may lose a message sent just before a stream is cancelled, so the host's abort is best effort: a commit it
// walks away from without even that publishes nothing and releases the provider.
func TestAbandonedTableCommitPublishesNothingAndReleasesTheProvider(t *testing.T) {
	provider := overridable()
	client, wire := commitClient(t, &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(provider)})
	_, err := client.CommitOverrides(t.Context(), base.Overrides{"c1": {"image": "kept"}}, nil)
	require.NoError(t, err)
	abandoned, err := settings.ConvertInterfaceToAny("abandoned")
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	stream, err := wire.CommitSettings(ctx)
	require.NoError(t, err)
	require.NoError(t, stream.Send(&settingspb.CommitSettingsRequest{Phase: &settingspb.CommitSettingsRequest_Proposal{
		Proposal: &settingspb.SettingsValues{Overrides: &settingspb.ConnectionOverrides{
			Connections: map[string]*settingspb.OverrideValues{"c1": {Values: map[string]*anypb.Any{"image": abandoned}}},
		}},
	}}))
	_, err = stream.Recv()
	require.NoError(t, err)
	cancel()
	_, err = client.CommitOverrides(t.Context(), base.Overrides{"c2": {"image": "next"}}, func(base.Overrides) error {
		require.Equal(t, "kept", image(provider, "c1"), "the abandoned table was not published")
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, "next", image(provider, "c2"))
}

func TestEmptyTableClearsEveryOverride(t *testing.T) {
	provider := overridable()
	client, _ := commitClient(t, &settings.SettingsPluginServer{Impl: settings.NewProviderWrapper(provider)})
	for _, empty := range []base.Overrides{{}, nil} {
		_, err := client.CommitOverrides(t.Context(), base.Overrides{"c1": {"image": "a"}}, nil)
		require.NoError(t, err)
		_, err = client.CommitOverrides(t.Context(), empty, nil)
		require.NoError(t, err)
		require.Equal(t, "base", image(provider, "c1"))
	}
}
