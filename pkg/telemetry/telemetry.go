// Package telemetry configures process-wide tracing and optional profiling from host environment settings.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/grafana/pyroscope-go"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.43.0"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
)

// Config holds telemetry settings read from environment variables.
type Config struct {
	Enabled           bool
	OTLPEndpoint      string
	AuthHeader        string
	AuthValue         string
	PluginID          string
	Profiling         bool
	PyroscopeEndpoint string
	// Protocol is the telemetry protocol version the host announced in
	// OMNIVIEW_TELEMETRY_PROTOCOL. Zero means the host announced none or an
	// unparsable value, which is a legacy host.
	Protocol int
}

// MinEgressProtocol is the lowest OMNIVIEW_TELEMETRY_PROTOCOL value at which
// the host receiver accepts gzip OTLP and pyroscope pushes on /ingest. Below
// it the SDK sends plain OTLP and starts no profiler.
const MinEgressProtocol = 2

// Provider holds the initialised telemetry subsystems for a plugin process.
type Provider struct {
	tracerProvider *sdktrace.TracerProvider
	profiler       *pyroscope.Profiler
	stopFollowing  func()

	shutdownOnce sync.Once
}

// configFromEnv reads telemetry config from environment variables.
func configFromEnv() Config {
	enabled, _ := strconv.ParseBool(os.Getenv("OMNIVIEW_TELEMETRY_ENABLED"))
	profiling, _ := strconv.ParseBool(os.Getenv("OMNIVIEW_TELEMETRY_PROFILING"))
	protocol, err := strconv.Atoi(strings.TrimSpace(os.Getenv("OMNIVIEW_TELEMETRY_PROTOCOL")))
	if err != nil {
		protocol = 0
	}
	return Config{
		Protocol:          protocol,
		Enabled:           enabled,
		OTLPEndpoint:      os.Getenv("OMNIVIEW_TELEMETRY_OTLP_ENDPOINT"),
		AuthHeader:        os.Getenv("OMNIVIEW_TELEMETRY_AUTH_HEADER"),
		AuthValue:         os.Getenv("OMNIVIEW_TELEMETRY_AUTH_VALUE"),
		PluginID:          os.Getenv("OMNIVIEW_PLUGIN_ID"),
		Profiling:         profiling,
		PyroscopeEndpoint: os.Getenv("OMNIVIEW_TELEMETRY_PYROSCOPE_ENDPOINT"),
	}
}

// LevelFromEnv returns the consent level the host passed at spawn in
// OMNIVIEW_TELEMETRY_LEVEL, or the default level when it passed none or an
// unknown one (an older host). The host sends later changes through
// SetTelemetryConfig.
func LevelFromEnv() privacy.Level {
	level, err := privacy.ParseLevel(os.Getenv("OMNIVIEW_TELEMETRY_LEVEL"))
	if err != nil {
		return privacy.DefaultLevel
	}
	return level
}

// InitFromEnv reads telemetry config from environment variables and initialises
// a TracerProvider (and optionally Pyroscope) for the plugin process.
// Returns nil, nil when telemetry is disabled.
func InitFromEnv() (*Provider, error) {
	return InitFromEnvWith(nil)
}

// InitFromEnvWith is InitFromEnv with the global tracer provider following
// state: at level off spans go to a noop provider, and they resume when the
// level rises, with no restart. A nil state leaves tracing on.
func InitFromEnvWith(state *live.State) (*Provider, error) {
	cfg := configFromEnv()
	if !cfg.Enabled {
		return nil, nil //nolint:nilnil // Disabled telemetry intentionally creates no provider and is not an error.
	}
	clientID := os.Getenv("OMNIVIEW_TELEMETRY_CLIENT_ID")
	attributes := []attribute.KeyValue{
		semconv.ServiceName("omniview.plugin." + cfg.PluginID),
		attribute.String("omniview.plugin.id", cfg.PluginID),
	}
	if clientID != "" {
		attributes = append(attributes, attribute.String("omniview.client.id", clientID))
	}

	res, err := resource.Merge(
		resource.Default(),
		resource.NewWithAttributes(semconv.SchemaURL, attributes...),
	)
	if err != nil {
		return nil, err
	}

	exp, err := otlptracehttp.New(context.Background(), traceExporterOptions(cfg)...)
	if err != nil {
		return nil, err
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithBatcher(exp, batchOptions()...),
	)

	otel.SetTextMapPropagator(propagation.TraceContext{})

	gated, cancel := live.NewSwitchTracerProvider(tp, state)
	p := &Provider{tracerProvider: tp, stopFollowing: cancel}

	if cfg.Profiling && cfg.Protocol >= MinEgressProtocol {
		if profCfg, ok := profilerConfig(cfg, clientID); ok {
			profiler, profErr := pyroscope.Start(profCfg)
			if profErr != nil {
				// Profiling failure is not fatal — install tracing without the
				// profiling wrapper and surface the error for diagnostics.
				otel.SetTracerProvider(gated)
				return p, fmt.Errorf("pyroscope start failed (continuing without profiling): %w", profErr)
			}
			p.profiler = profiler
			otel.SetTracerProvider(newSpanNameLabelProvider(gated))
			return p, nil
		}
	}

	otel.SetTracerProvider(gated)
	return p, nil
}

// Batch span processor settings from plugin plan 03 §2.3.
const (
	batchTimeout   = 30 * time.Second
	maxBatchSize   = 2048
	maxQueueLength = 8192
)

func batchOptions() []sdktrace.BatchSpanProcessorOption {
	return []sdktrace.BatchSpanProcessorOption{
		sdktrace.WithBatchTimeout(batchTimeout),
		sdktrace.WithMaxExportBatchSize(maxBatchSize),
		sdktrace.WithMaxQueueSize(maxQueueLength),
	}
}

// traceExporterOptions builds the OTLP/HTTP options for the host receiver.
// Gzip is on only when the host announces a protocol that accepts it; an older
// host rejects gzip bodies.
func traceExporterOptions(cfg Config) []otlptracehttp.Option {
	opts := []otlptracehttp.Option{
		otlptracehttp.WithEndpointURL(cfg.OTLPEndpoint),
	}
	if cfg.Protocol >= MinEgressProtocol {
		opts = append(opts, otlptracehttp.WithCompression(otlptracehttp.GzipCompression))
	}
	if cfg.AuthHeader != "" && cfg.AuthValue != "" {
		opts = append(opts, otlptracehttp.WithHeaders(map[string]string{cfg.AuthHeader: cfg.AuthValue}))
	}
	return opts
}

// profilerConfig builds the pyroscope config that pushes to the host receiver.
// It returns false, and logs at Debug, when the endpoint is empty or not a
// loopback address: a plugin never profiles to a remote server.
func profilerConfig(cfg Config, clientID string) (pyroscope.Config, bool) {
	endpoint, ok := loopbackEndpoint(cfg.PyroscopeEndpoint)
	if !ok {
		slog.Debug("telemetry: profiler not started, endpoint is not a loopback address")
		return pyroscope.Config{}, false
	}
	var tags map[string]string
	if clientID != "" {
		tags = map[string]string{"omniview_client_id": clientID}
	}
	var headers map[string]string
	if cfg.AuthValue != "" {
		headers = map[string]string{"Authorization": "Bearer " + cfg.AuthValue}
	}
	return pyroscope.Config{
		ApplicationName: "omniview.plugin." + cfg.PluginID,
		ServerAddress:   endpoint,
		HTTPHeaders:     headers,
		Tags:            tags,
		DisableGCRuns:   true,
		ProfileTypes: []pyroscope.ProfileType{
			pyroscope.ProfileCPU,
			pyroscope.ProfileAllocSpace,
			pyroscope.ProfileGoroutines,
		},
	}, true
}

// loopbackEndpoint returns the endpoint as an http(s) URL when its host is
// localhost or a loopback IP. A scheme-less endpoint gets http://.
func loopbackEndpoint(raw string) (string, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", false
	}
	if !strings.Contains(raw, "://") {
		raw = "http://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		return "", false
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return raw, true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return raw, true
	}
	return "", false
}

// Shutdown gracefully stops all telemetry subsystems. Safe to call multiple times.
func (p *Provider) Shutdown(ctx context.Context) error {
	var shutdownErr error
	p.shutdownOnce.Do(func() {
		if p.stopFollowing != nil {
			p.stopFollowing()
		}
		if p.tracerProvider != nil {
			shutdownErr = p.tracerProvider.Shutdown(ctx)
		}
		if p.profiler != nil {
			shutdownErr = errors.Join(shutdownErr, p.profiler.Stop())
		}
	})
	return shutdownErr
}
