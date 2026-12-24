package sdk

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/hashicorp/go-plugin"
	"go.uber.org/zap"
	"google.golang.org/grpc"

	"github.com/omniviewdev/plugin-sdk/internal/credentialgen"
	credchannel "github.com/omniviewdev/plugin-sdk/internal/credentialwire/channel"
	logging "github.com/omniviewdev/plugin-sdk/log"
	pkgsettings "github.com/omniviewdev/plugin-sdk/settings"

	"github.com/omniviewdev/plugin-sdk/pkg/activity"
	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/diagnostics"
	"github.com/omniviewdev/plugin-sdk/pkg/profiling"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	rp "github.com/omniviewdev/plugin-sdk/pkg/resource/v2/plugin"
	"github.com/omniviewdev/plugin-sdk/pkg/state"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/crash"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/errclass"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
	"github.com/omniviewdev/plugin-sdk/pkg/utils"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostconnections"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/hostgraph"
	"github.com/omniviewdev/plugin-sdk/pkg/v1/lifecycle"
	sdksettings "github.com/omniviewdev/plugin-sdk/pkg/v1/settings"
)

// CurrentProtocolVersion is the SDK protocol version that this SDK release
// implements. It is used as the key in go-plugin's VersionedPlugins map so
// that the engine and plugin can negotiate the highest common version.
const CurrentProtocolVersion = 1

// LogLevelEnvironment names the environment variable the host uses to set the
// initial plugin log level (trace, debug, info, warn, error). It is ignored when
// PluginOpts.Debug is set.
const LogLevelEnvironment = "OMNIVIEW_PLUGIN_LOG_LEVEL"

// PluginOpts is the options for creating a new plugin.
type PluginOpts struct {
	// ID is the unique identifier for the plugin
	ID string

	// Settings is a list of settings to be used by the plugin, shown as one page.
	// A zero Order takes the setting's position in the slice. Set either Settings
	// or SettingsPages, not both.
	Settings []pkgsettings.Setting

	// SettingsPages declares the plugin's settings pages in display order. The first
	// is the root page (ID "plugin"); every other page must set Parent to another
	// page of this plugin. A zero Order takes the page's position in the slice;
	// no other page may have an Order at or below the root's.
	// Setting IDs must be unique across all pages.
	SettingsPages []pkgsettings.Category

	// Debug is the debug mode for the plugin
	Debug bool
}

// Plugin owns capability registration and process logging. Finish registration
// before serving; registration and metadata access are not synchronized.
type Plugin struct {
	// settingsProvider is the settings provider for the plugin.
	SettingsProvider pkgsettings.Provider
	// pluginMap is the map of plugins we can dispense. Each plugin entry in the map
	// is a plugin capability.
	pluginMap       map[string]plugin.Plugin
	Log             logging.Logger
	LogLevel        *logging.LevelController
	runtimeBackend  *logging.HCLBackend
	profiler        *profiling.Service
	hostConnections *hostconnections.Binding
	activities      activity.Binding
	hostGraph       hostgraph.Binding
	telemetry       *live.State
	// meta holds metadata for the plugin, found inside of the plugin.yaml
	// file in the same directory as the plugin.
	meta config.PluginMeta
	// describe is whether this run only describes the plugin (see DescribeEnvironment).
	describe bool
}

// NewPlugin creates a new plugin with the given configuration. This should be instantiated
// within your main function for your plugin and passed to the Register* functions to add
// capabilities to the plugin.
func NewPlugin(opts PluginOpts) *Plugin {
	describe := describeRequested()
	meta := config.PluginMeta{ID: opts.ID}
	var ignoredKeys []string
	// A describe run opens no state and reads no manifest (see DescribeEnvironment).
	if !describe { //nolint:nestif // The manifest load as it was, under the one branch that describe mode adds.
		path, err := state.OpenPluginRoot(opts.ID)
		if err != nil {
			panic(err)
		}
		defer path.Close()
		if pathErr := state.RejectSymlink(path, "plugin.yaml"); pathErr != nil {
			panic(pathErr)
		}
		file, err := path.Open("plugin.yaml")
		if err != nil {
			panic(err)
		}
		defer file.Close()

		// load in the plugin configuration
		meta = config.PluginMeta{}
		if ignoredKeys, err = meta.LoadRunning(file); err != nil {
			panic(err)
		}
		if meta.ID != opts.ID {
			panic("plugin.yaml ID differs from requested plugin ID")
		}
	}

	pages, err := resolveSettingsPages(&opts)
	if err != nil {
		panic(err)
	}
	// every setting lives in the single "plugin" store category so IDs and stored
	// values do not depend on the page layout
	settings := make(map[string]pkgsettings.Setting)
	for i := range pages {
		for id := range pages[i].Settings {
			s := pages[i].Settings[id]
			if s.ConnectionOverridable && !s.Overridable() {
				panic("setting " + s.ID + " cannot be ConnectionOverridable: it is Sensitive, a Password or RequiresRestart")
			}
			settings[id] = s
		}
	}

	level := logging.NewLevelController(logging.LevelInfo)
	if opts.Debug {
		level.Set(logging.LevelDebug)
	}
	// The host passes its plugin log ship level here. Debug mode wins, and an
	// invalid value keeps Info; the warning is emitted once the logger exists.
	invalidEnvLevel := ""
	if envLevel := os.Getenv(LogLevelEnvironment); !opts.Debug && envLevel != "" {
		if parsed, parseErr := logging.ParseLevel(envLevel); parseErr == nil {
			level.Set(parsed)
		} else {
			invalidEnvLevel = envLevel
		}
	}

	runtimeBackend := logging.NewDefaultHCLBackend(meta.ID, level.Level()).Named("runtime")
	sdkLogger := logging.New(logging.Config{
		Name:    "plugin",
		Level:   level,
		Backend: runtimeBackend,
		Fields: []logging.Field{
			logging.String("plugin_id", opts.ID),
		},
	})
	logging.SetDefault(sdkLogger)
	if invalidEnvLevel != "" {
		sdkLogger.Warnw(context.Background(), "invalid "+LogLevelEnvironment,
			"value", invalidEnvLevel)
	}
	if len(ignoredKeys) > 0 {
		sdkLogger.Warnw(context.Background(), "plugin.yaml has keys that this SDK does not know; they are ignored",
			"keys", strings.Join(ignoredKeys, ", "))
	}

	// init the settings provider
	settingsProvider := pkgsettings.NewProvider(pkgsettings.ProviderOpts{
		Logger:   zap.S(),
		PluginID: opts.ID,
		PluginSettings: []pkgsettings.Category{
			{
				ID:       "plugin",
				Settings: settings,
			},
		},
	})

	// setup the settings plugin by default
	plugins := map[string]plugin.Plugin{
		"settings": &sdksettings.SettingsPlugin{
			Impl: sdksettings.NewProviderWrapperWithPages(settingsProvider, pages),
		},
	}

	return &Plugin{
		describe:         describe,
		telemetry:        live.New(telemetry.LevelFromEnv()),
		Log:              sdkLogger,
		LogLevel:         level,
		runtimeBackend:   runtimeBackend,
		meta:             meta,
		pluginMap:        plugins,
		SettingsProvider: settingsProvider,
	}
}

// RegisterCapability installs or replaces a transport and binds utility consumers
// to the resource provider's sole configured connection registry.
func (p *Plugin) RegisterCapability(capability string, registration plugin.Plugin) {
	if p == nil {
		panic("plugin cannot be nil when registering capability")
	}
	if capability == "" {
		panic("capability cannot be empty when registering capability")
	}
	// just to be safe, not really necessary
	if p.pluginMap == nil {
		p.pluginMap = make(map[string]plugin.Plugin)
	}

	if p.hostConnections == nil {
		p.hostConnections = &hostconnections.Binding{}
	}
	if consumer, ok := registration.(interface {
		BindHostConnections(*hostconnections.Binding)
	}); ok {
		consumer.BindHostConnections(p.hostConnections)
	}
	// A delegated connection action runs under the process-wide binding. The resource
	// transport cannot import the binding's package, so it takes it as an interface.
	if resource, managed := registration.(*rp.GRPCPlugin); managed {
		resource.BindConnections(p.hostConnections)
	}
	// Registration is replaceable before Serve. Detach the old pair even
	// when its successor is not a managed resource or consumes no slots.
	pairChanged := capability == "resource" || capability == "credential"
	if pairChanged && p.pluginMap[capability] != nil {
		credentialgen.BindSources(p.pluginMap["credential"], nil)
	}
	p.pluginMap[capability] = registration
	if pairChanged {
		if resource, managed := p.pluginMap["resource"].(*rp.GRPCPlugin); managed {
			credentialgen.BindSources(p.pluginMap["credential"], resource.Impl)
		}
	}
	p.bindConnectionContexts()
}

func (p *Plugin) bindConnectionContexts() {
	resource, ok := p.pluginMap["resource"].(*rp.GRPCPlugin)
	if !ok {
		return
	}
	provider, ok := resource.Impl.(resourcev2.ConnectionContextProvider)
	if !ok {
		return
	}
	for _, capability := range p.pluginMap {
		if consumer, ok := capability.(resourcev2.ConnectionContextConsumer); ok {
			consumer.BindConnectionContextProvider(provider)
		}
	}
}

// GetPluginMap returns the plugin map for the plugin based on the capabilities that have been
// registered.
func (p *Plugin) GetPluginMap() map[string]plugin.Plugin {
	return p.pluginMap
}

// GetMeta returns metadata by value; nested containers remain shared and must not be mutated.
func (p *Plugin) GetMeta() config.PluginMeta {
	return p.meta
}

// GetPluginID returns the ID loaded from the installed plugin manifest.
func (p *Plugin) GetPluginID() string {
	return p.meta.ID
}

// GRPCServerFactory builds a server with SDK middleware and the default logger.
func GRPCServerFactory(opts []grpc.ServerOption) *grpc.Server {
	return GRPCServerFactoryWithLogger(logging.Default(), opts)
}

// GRPCServerFactoryWithLogger builds a server with resource wire limits and SDK middleware.
func GRPCServerFactoryWithLogger(log logging.Logger, opts []grpc.ServerOption) *grpc.Server {
	return grpc.NewServer(utils.RegisterServerOpts(append(opts, rp.ServerOptions()...), log)...)
}

// GRPCDialOptions returns SDK context propagation and tracing options using the default logger.
func GRPCDialOptions() []grpc.DialOption {
	return withClientOpts(nil, logging.Default())
}

// GRPCDialOptionsWithLogger returns SDK context propagation and tracing options using log.
func GRPCDialOptionsWithLogger(log logging.Logger) []grpc.DialOption {
	return withClientOpts(nil, log)
}

// SetLogLevel changes both SDK and runtime logging; nil plugins or controllers are ignored.
func (p *Plugin) SetLogLevel(level logging.Level) {
	if p == nil || p.LogLevel == nil {
		return
	}
	p.LogLevel.Set(level)
	if p.runtimeBackend != nil {
		p.runtimeBackend.SetLevel(level)
	}
}

// Serve begins serving the plugin after all capabilities have been registered.
// It auto-registers lifecycle RPC and leaves handshake transport to go-plugin.
// The host owns development process supervision; the SDK never advertises or
// removes legacy .devinfo records.
// It serves CurrentProtocolVersion; the manifest does not name a protocol.
func (p *Plugin) Serve() {
	if p.describe {
		p.describeAndReturn()
		return
	}
	p.profiler = p.startProfiling()
	if p.hostConnections == nil {
		p.hostConnections = &hostconnections.Binding{}
	}
	defer p.hostConnections.Close()
	defer p.activities.Close()
	defer p.hostGraph.Close()
	if binding, ok := p.pluginMap[capability.Credential.String()].(io.Closer); ok {
		defer binding.Close()
	}
	defer p.profiler.Close()
	// Settings handlers end with the plugin: none runs once Serve returns.
	if closer, ok := p.SettingsProvider.(io.Closer); ok {
		defer closer.Close()
	}

	if p.telemetry == nil {
		p.telemetry = live.New(telemetry.LevelFromEnv())
	}
	telemetryProvider, err := telemetry.InitFromEnvWith(p.telemetry)
	if err != nil {
		p.Log.Warn(context.Background(), "telemetry init failed, continuing without",
			logging.Error(err))
	}
	if telemetryProvider != nil {
		defer func() {
			if shutdownErr := telemetryProvider.Shutdown(context.Background()); shutdownErr != nil {
				p.Log.Warn(context.Background(), "telemetry shutdown failed", logging.Error(shutdownErr))
			}
		}()
	}

	closeCrash := p.installCrashCapture()
	writer := newWriterEvidence(p.telemetry)

	server := p.registerLifecycle()
	defer server.CloseTelemetry()
	telemetry.Health().SetReady()
	plugin.Serve(&plugin.ServeConfig{
		HandshakeConfig: HandshakeConfig(p.meta.ID),
		VersionedPlugins: map[int]plugin.PluginSet{
			CurrentProtocolVersion: p.pluginMap,
		},
		GRPCServer: func(opts []grpc.ServerOption) *grpc.Server {
			if writer != nil {
				opts = append(opts, grpc.StatsHandler(writer))
			}
			return GRPCServerFactoryWithLogger(p.Log, p.credentialServerOptions(opts))
		},
	})
	// Not deferred: a panic unwinding through Serve must keep its crash output.
	closeCrash()
}

// installCrashCapture starts file-mode crash capture when the host set
// OMNIVIEW_CRASH_DIR and this process is not a crash monitor. The returned
// function marks the session as cleanly shut down; call it only on a normal
// return. An install failure is logged at Debug with its error class and the
// plugin runs without capture.
func (p *Plugin) installCrashCapture() func() {
	noop := func() {}
	dir := os.Getenv(crash.EnvMonitorDir)
	if dir == "" || os.Getenv(crash.EnvMonitor) == "1" {
		return noop
	}
	session, err := crash.Install(dir, crash.Options{Meta: crash.Meta{
		Service:    "omniview.plugin." + p.meta.ID,
		PluginID:   p.meta.ID,
		AppVersion: p.meta.Version,
	}})
	if err != nil {
		p.Log.Debugw(context.Background(), "crash capture unavailable", "error_type", errclass.Classify(err).ErrorType)
		return noop
	}
	return func() {
		if closeErr := session.Close(); closeErr != nil {
			p.Log.Debugw(context.Background(), "crash capture close failed", "error_type", errclass.Classify(closeErr).ErrorType)
		}
	}
}

func (p *Plugin) credentialServerOptions(opts []grpc.ServerOption) []grpc.ServerOption {
	if p.pluginMap[capability.Credential.String()] == nil {
		return opts
	}
	return append(opts, grpc.StatsHandler(credchannel.ConnectionObserver{}))
}

// registerLifecycle auto-registers the PluginLifecycle gRPC service.
// It reads the current plugin map to build the capabilities list.
func (p *Plugin) registerLifecycle() *lifecycle.Server {
	caps := slices.Sorted(maps.Keys(p.pluginMap))
	server := &lifecycle.Server{
		PluginID:           p.meta.ID,
		Version:            p.meta.Version,
		SDKProtocolVersion: CurrentProtocolVersion,
		Capabilities:       caps,
		HostConnections:    p.hostConnections,
		Activities:         &p.activities,
		HostGraph:          &p.hostGraph,
		Telemetry:          p.telemetry,
		ProfilingStatus:    p.profilingStatus,
		Diagnostics:        diagnostics.Default().SnapshotFor,
		SensitiveLiterals:  telemetry.SensitiveLiterals,
		StartUnixNano:      diagnostics.Default().StartUnixNano(),
	}
	p.pluginMap["lifecycle"] = &lifecycle.Plugin{Impl: server}
	return server
}

// TelemetrySettings returns the telemetry settings the host sent this process.
// Use its Ref for local pseudonyms such as
// omniview.connection.ref; it returns "" without a key or host callback.
func (p *Plugin) TelemetrySettings() *live.State {
	return p.telemetry
}

// Activities returns the process-scoped reporter. Calls fail until the host binds
// the callback service; reporting never grants access to delegated connections.
func (p *Plugin) Activities() activity.Reporter {
	return &p.activities
}

// HostGraph returns the process-scoped reader of the graph the host keeps of this plugin's own connections. Calls
// return hostgraph.ErrUnavailable until the host binds the callback service, which it does for a plugin that has a
// backend; reading never grants access to the connections of another plugin, and the host decides what the plugin
// reads.
func (p *Plugin) HostGraph() hostgraph.Service {
	return &p.hostGraph
}

// RegisterResourcePlugin registers the resource-v2 provider. The catalog is
// required; finite operations are independently optional and catalog-qualified.
// Resource wire negotiation does not change unrelated utility protocol versions.
func RegisterResourcePlugin(p *Plugin, provider resourcev2.Provider) {
	if p == nil || provider == nil {
		panic("plugin and resource provider must not be nil")
	}
	p.RegisterCapability("resource", &rp.GRPCPlugin{
		Impl:             provider,
		SettingsProvider: p.SettingsProvider,
		OwnerID:          p.GetPluginID(),
	})
}

// startProfiling requires an explicit host opt-in and always chooses a fresh port.
func (p *Plugin) startProfiling() *profiling.Service {
	service := profiling.New(profiling.Config{
		Enabled: os.Getenv("OMNIVIEW_PLUGIN_PPROF_ENABLED") == "true",
		Port:    0,
	}, "environment")
	if err := service.Start(); err != nil {
		p.Log.Warn(context.Background(), "profiling init failed, continuing without", logging.Error(err))
	}
	return service
}

func (p *Plugin) profilingStatus() profiling.Status {
	if p.profiler == nil {
		return profiling.Status{}
	}
	return p.profiler.GetStatus()
}

// resolveSettingsPages turns the Settings shorthand or SettingsPages into validated,
// ordered pages. Slice position becomes Order wherever Order is zero.
func resolveSettingsPages(opts *PluginOpts) ([]pkgsettings.Category, error) {
	if len(opts.Settings) > 0 && len(opts.SettingsPages) > 0 {
		return nil, errors.New("plugin options set both Settings and SettingsPages; use one")
	}
	if len(opts.SettingsPages) == 0 {
		return legacySettingsPage(opts)
	}
	pages := make([]pkgsettings.Category, len(opts.SettingsPages))
	for i := range opts.SettingsPages {
		page, err := checkSettingsPage(opts.SettingsPages[i], i, pages)
		if err != nil {
			return nil, err
		}
		pages[i] = page
	}
	if err := pkgsettings.ValidateCategories(pages); err != nil {
		return nil, err
	}
	return pages, nil
}

// legacySettingsPage wraps the Settings shorthand in a single root page.
func legacySettingsPage(opts *PluginOpts) ([]pkgsettings.Category, error) {
	seen := make(map[string]bool, len(opts.Settings))
	for i := range opts.Settings {
		if seen[opts.Settings[i].ID] {
			return nil, fmt.Errorf("setting %q is declared more than once", opts.Settings[i].ID)
		}
		seen[opts.Settings[i].ID] = true
	}
	pages := []pkgsettings.Category{
		pkgsettings.NewCategory(sdksettings.LegacyCategoryID, "", opts.Settings...),
	}
	if err := pkgsettings.ValidateCategories(pages); err != nil {
		return nil, err
	}
	return pages, nil
}

// checkSettingsPage defaults and validates the page at index i; pages holds the pages resolved so far.
func checkSettingsPage(page pkgsettings.Category, i int, pages []pkgsettings.Category) (pkgsettings.Category, error) {
	switch {
	case i == 0 && page.ID == "":
		page.ID = sdksettings.LegacyCategoryID
	case i == 0 && page.ID != sdksettings.LegacyCategoryID:
		return page, fmt.Errorf("first settings page must have ID %q, got %q", sdksettings.LegacyCategoryID, page.ID)
	case i > 0 && page.Parent == "":
		return page, fmt.Errorf("settings page %q must set Parent to another page of this plugin", page.ID)
	}
	if page.Order == 0 {
		page.Order = int32(i + 1) //nolint:gosec // declared lists are far below int32 range
	}
	if i > 0 && page.Order <= pages[0].Order {
		return page, fmt.Errorf(
			"settings page %q has Order %d, which must exceed the root page's %d", page.ID, page.Order, pages[0].Order)
	}
	return page, nil
}
