package settings

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/emptypb"

	settingspb "github.com/omniviewdev/plugin-sdk/proto/v1/settings"
	base "github.com/omniviewdev/plugin-sdk/settings"
)

func ptr[T any](v T) *T { return &v }

func richSetting() base.Setting {
	return base.Setting{
		ID: "retries", Label: "Retries", Type: base.Integer, Default: 3, Value: 3,
		Options: []base.SettingOption{
			{Label: "A", Value: "a", Disabled: true, Group: "Letters"},
			{Label: "B", Value: "b"},
		},
		Group: "network", Order: 7, Display: base.DisplaySlider, Editor: "plugin:retry-editor",
		Placeholder: "3", Unit: "s", Min: ptr(0.0), Max: ptr(10.5), Step: ptr(0.5),
		Keywords:    []string{"attempts", "backoff"},
		VisibleWhen: &base.Condition{Setting: "mode", Equals: "custom"},
		EnabledWhen: &base.Condition{
			All: []base.Condition{
				{Setting: "mode", In: []any{"custom", "auto"}},
				{Any: []base.Condition{
					{Setting: "flag", Truthy: ptr(false)},
					{Setting: "mode", NotEquals: "off"},
				}},
			},
		},
		DisabledReason: "Needs custom mode.", Advanced: true, Deprecated: "Use timeout.",
	}
}

func listCategories(t *testing.T, p Provider) ([]base.Category, error) {
	t.Helper()
	lister, ok := p.(CategoryLister)
	require.True(t, ok, "provider must implement CategoryLister")
	return lister.ListCategories()
}

func wireCategory(t *testing.T, c *base.Category) base.Category {
	t.Helper()
	wire, err := proto.Marshal(ToProtoCategory(c))
	require.NoError(t, err)
	var received settingspb.SettingsCategory
	require.NoError(t, proto.Unmarshal(wire, &received))
	got, err := FromProtoCategory(&received)
	require.NoError(t, err)
	return got
}

func TestCategoryWireRoundTripPreservesEveryNewField(t *testing.T) {
	in := base.Category{
		ID: "network", Label: "Network", Description: "d", Icon: "i",
		Parent: "plugin", Order: 4, Keywords: []string{"proxy"}, Page: "plugin:net", PageOnly: true,
		Groups: []base.Group{
			{ID: "network", Label: "Connection", Description: "g", Collapsed: true, Order: 2,
				VisibleWhen: &base.Condition{Setting: "retries", Equals: float64(3)}},
			{ID: "inner", Label: "Inner", Parent: "network"},
		},
		Settings: map[string]base.Setting{"retries": richSetting()},
	}
	got := wireCategory(t, &in)

	want := in.Settings["retries"]
	gotSetting := got.Settings["retries"]
	require.Equal(t, want.Group, gotSetting.Group)
	require.Equal(t, want.Order, gotSetting.Order)
	require.Equal(t, want.Display, gotSetting.Display)
	require.Equal(t, want.Editor, gotSetting.Editor)
	require.Equal(t, want.Placeholder, gotSetting.Placeholder)
	require.Equal(t, want.Unit, gotSetting.Unit)
	require.Equal(t, want.Min, gotSetting.Min)
	require.Equal(t, want.Max, gotSetting.Max)
	require.Equal(t, want.Step, gotSetting.Step)
	require.Equal(t, want.Keywords, gotSetting.Keywords)
	require.Equal(t, want.DisabledReason, gotSetting.DisabledReason)
	require.Equal(t, want.Advanced, gotSetting.Advanced)
	require.Equal(t, want.Deprecated, gotSetting.Deprecated)
	require.Equal(t, want.Options, gotSetting.Options)
	require.Equal(t, &base.Condition{Setting: "mode", Equals: "custom"}, gotSetting.VisibleWhen)
	require.Equal(t, &base.Condition{
		All: []base.Condition{
			{Setting: "mode", In: []any{"custom", "auto"}},
			{Any: []base.Condition{
				{Setting: "flag", Truthy: ptr(false)},
				{Setting: "mode", NotEquals: "off"},
			}},
		},
	}, gotSetting.EnabledWhen)

	in.Settings = nil
	got.Settings = nil
	in.Groups[0].VisibleWhen.Equals = float64(3)
	require.Equal(t, in, got)
}

func TestSettingWireRoundTripKeepsAbsentNumbersNil(t *testing.T) {
	got := wireCategory(t, &base.Category{
		ID:       "p",
		Settings: map[string]base.Setting{"x": {ID: "x", Type: base.Integer, Default: 1, Min: ptr(0.0)}},
	})
	s := got.Settings["x"]
	require.Equal(t, ptr(0.0), s.Min, "explicit zero must survive")
	require.Nil(t, s.Max)
	require.Nil(t, s.Step)
	require.Nil(t, s.VisibleWhen)
	require.Nil(t, s.EnabledWhen)
}

func serveSettings(t *testing.T, impl settingspb.SettingsPluginServer) settingspb.SettingsPluginClient {
	t.Helper()
	listener := bufconn.Listen(1024 * 1024)
	server := grpc.NewServer()
	settingspb.RegisterSettingsPluginServer(server, impl)
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { server.Stop(); _ = listener.Close() })
	conn, err := grpc.NewClient(
		"passthrough:///categories",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return listener.DialContext(ctx)
		}),
	)
	require.NoError(t, err)
	t.Cleanup(func() { _ = conn.Close() })
	return settingspb.NewSettingsPluginClient(conn)
}

func layoutProvider() Provider {
	pages := []base.Category{
		{ID: "plugin", Label: "Kubernetes", Order: 1, Settings: map[string]base.Setting{
			"a": {ID: "a", Label: "A", Type: base.Text, Default: "x", Order: 2},
			"b": {ID: "b", Label: "B", Type: base.Text, Default: "y", Order: 1},
		}},
		{ID: "zeta", Label: "Zeta", Parent: "plugin", Order: 3, Settings: map[string]base.Setting{
			"z": {ID: "z", Label: "Z", Type: base.Toggle, Default: false},
		}},
		{ID: "alpha", Label: "Alpha", Parent: "plugin", Order: 2, Settings: map[string]base.Setting{}},
	}
	all := map[string]base.Setting{}
	for i := range pages {
		for id, s := range pages[i].Settings {
			all[id] = s
		}
	}
	store := base.NewProvider(base.ProviderOpts{
		PluginSettings: []base.Category{{ID: "plugin", Settings: all}},
	})
	return NewProviderWrapperWithPages(store, pages)
}

func TestListCategoriesReturnsDeclaredOrderAndLiveValues(t *testing.T) {
	impl := &SettingsPluginServer{Impl: layoutProvider()}
	client := &Client{client: serveSettings(t, impl)}

	cats, err := client.ListCategories()
	require.NoError(t, err)
	var ids []string
	for i := range cats {
		ids = append(ids, cats[i].ID)
	}
	require.Equal(t, []string{"plugin", "alpha", "zeta"}, ids, "Order, not map or ID order")
	require.Equal(t, "plugin", cats[1].Parent)
	require.Len(t, cats[0].Settings, 2)
	require.Equal(t, int32(1), cats[0].Settings["b"].Order)
	require.Contains(t, cats[2].Settings, "z")

	ordered := cats[0].OrderedSettings()
	require.Equal(t, "b", ordered[0].ID)
	require.Equal(t, "a", ordered[1].ID)
}

func TestListSettingsUnchangedForOldHosts(t *testing.T) {
	impl := &SettingsPluginServer{Impl: layoutProvider()}
	resp, err := serveSettings(t, impl).ListSettings(context.Background(), &emptypb.Empty{})
	require.NoError(t, err)
	// Old hosts keep seeing the flat plugin category: every setting, unique IDs.
	require.ElementsMatch(t, []string{"a", "b", "z"}, keys(resp.GetSettings()))
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

// oldPlugin predates ListCategories: the embedded Unimplemented server answers it.
type oldPlugin struct {
	settingspb.UnimplementedSettingsPluginServer
}

func (oldPlugin) ListSettings(context.Context, *emptypb.Empty) (*settingspb.ListSettingsResponse, error) {
	return &settingspb.ListSettingsResponse{Settings: map[string]*settingspb.Setting{
		"a": ToProtoSetting(base.Setting{ID: "a", Label: "A", Type: base.Text, Default: "x", Value: "x"}),
	}}, nil
}

func TestClientListCategoriesFallsBackToListSettingsForOldPlugins(t *testing.T) {
	client := &Client{client: serveSettings(t, oldPlugin{})}
	cats, err := client.ListCategories()
	require.NoError(t, err)
	require.Len(t, cats, 1)
	require.Equal(t, LegacyCategoryID, cats[0].ID)
	require.Equal(t, "A", cats[0].Settings["a"].Label)
}

func TestWrapperWithoutPagesExposesStoreCategoriesInOrder(t *testing.T) {
	store := base.NewProvider(base.ProviderOpts{PluginSettings: []base.Category{
		{ID: "plugin", Order: 2, Settings: map[string]base.Setting{}},
		{ID: "first", Order: 1, Settings: map[string]base.Setting{}},
	}})
	cats, err := listCategories(t, NewProviderWrapper(store))
	require.NoError(t, err)
	require.Equal(t, "first", cats[0].ID)
	require.Equal(t, "plugin", cats[1].ID)
}

func TestServerWithoutCategoryListerAnswersUnimplemented(t *testing.T) {
	// Embedding the interface hides ListCategories, like a third-party Provider.
	type plain struct{ Provider }
	client := serveSettings(t, &SettingsPluginServer{Impl: plain{layoutProvider()}})
	_, err := client.ListCategories(context.Background(), &emptypb.Empty{})
	require.Equal(t, codes.Unimplemented, status.Code(err))

	// and the SDK client then falls back to the flat list
	cats, err := (&Client{client: client}).ListCategories()
	require.NoError(t, err)
	require.Len(t, cats, 1)
	require.Len(t, cats[0].Settings, 3)
}

func TestListCategoriesReturnsDetachedPages(t *testing.T) {
	p := NewProviderWrapperWithPages(
		base.NewProvider(base.ProviderOpts{PluginSettings: []base.Category{{ID: "plugin", Settings: map[string]base.Setting{
			"a": {ID: "a", Type: base.Text, Default: "x"},
		}}}}),
		[]base.Category{{
			ID: "plugin", Keywords: []string{"k"},
			Groups: []base.Group{{
				ID: "g", Label: "G", VisibleWhen: &base.Condition{Setting: "a", In: []any{"x"}},
			}},
			Settings: map[string]base.Setting{"a": {ID: "a"}},
		}},
	)
	first, err := listCategories(t, p)
	require.NoError(t, err)
	first[0].Keywords[0] = "mutated"
	first[0].Groups[0].ID = "mutated"
	first[0].Groups[0].VisibleWhen.In[0] = "mutated"

	again, err := listCategories(t, p)
	require.NoError(t, err)
	require.Equal(t, "k", again[0].Keywords[0])
	require.Equal(t, "g", again[0].Groups[0].ID)
	require.Equal(t, "x", again[0].Groups[0].VisibleWhen.In[0])
}

func TestFromProtoCategoryRejectsUndecodableOrMiskeyedSettings(t *testing.T) {
	good := ToProtoSetting(base.Setting{ID: "a", Type: base.Text, Default: "x"})
	for name, settings := range map[string]map[string]*settingspb.Setting{
		"key differs from id": {"b": good},
		"empty id":            {"a": {Label: "no id"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := FromProtoCategory(&settingspb.SettingsCategory{Id: "p", Settings: settings})
			require.Error(t, err)
		})
	}
}
