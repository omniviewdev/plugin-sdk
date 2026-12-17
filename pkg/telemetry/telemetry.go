// Package telemetry configures process-wide tracing and optional profiling from host environment settings.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"sync"

	otelpyroscope "github.com/grafana/otel-profiling-go"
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
}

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
	return Config{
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

	opts := []otlptracehttp.Option{
		otlptracehttp.WithEndpointURL(cfg.OTLPEndpoint),
	}
	if cfg.AuthHeader != "" && cfg.AuthValue != "" {
		opts = append(opts, otlptracehttp.WithHeaders(map[string]string{cfg.AuthHeader: cfg.AuthValue}))
	}
	exp, err := otlptracehttp.New(context.Background(), opts...)
	if err != nil {
		return nil, err
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithResource(res),
		sdktrace.WithBatcher(exp),
	)

	otel.SetTextMapPropagator(propagation.TraceContext{})

	gated, cancel := live.NewSwitchTracerProvider(tp, state)
	p := &Provider{tracerProvider: tp, stopFollowing: cancel}

	if cfg.Profiling && cfg.PyroscopeEndpoint != "" {
		var tags map[string]string
		if clientID != "" {
			tags = map[string]string{"omniview_client_id": clientID}
		}
		profiler, profErr := pyroscope.Start(pyroscope.Config{
			ApplicationName: "omniview.plugin." + cfg.PluginID,
			ServerAddress:   cfg.PyroscopeEndpoint,
			Tags:            tags,
			ProfileTypes: []pyroscope.ProfileType{
				pyroscope.ProfileCPU,
				pyroscope.ProfileAllocSpace,
				pyroscope.ProfileGoroutines,
			},
		})
		if profErr != nil {
			// Profiling failure is not fatal — install tracing without the
			// profiling wrapper and surface the error for diagnostics.
			otel.SetTracerProvider(gated)
			return p, fmt.Errorf("pyroscope start failed (continuing without profiling): %w", profErr)
		}
		p.profiler = profiler
		otel.SetTracerProvider(otelpyroscope.NewTracerProvider(gated))
		return p, nil
	}

	otel.SetTracerProvider(gated)
	return p, nil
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
