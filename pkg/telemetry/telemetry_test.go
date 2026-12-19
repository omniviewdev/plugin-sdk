package telemetry

import (
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"runtime/pprof"
	"testing"
	"time"

	"github.com/grafana/pyroscope-go"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	collectortrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

func TestConfigFromEnv_Disabled(t *testing.T) {
	t.Setenv("OMNIVIEW_TELEMETRY_ENABLED", "false")
	t.Setenv("OMNIVIEW_PLUGIN_ID", "test-plugin")

	cfg := configFromEnv()
	assert.False(t, cfg.Enabled)
	assert.Equal(t, "test-plugin", cfg.PluginID)
}

func TestConfigFromEnv_Enabled(t *testing.T) {
	t.Setenv("OMNIVIEW_TELEMETRY_ENABLED", "true")
	t.Setenv("OMNIVIEW_TELEMETRY_OTLP_ENDPOINT", "localhost:4318")
	t.Setenv("OMNIVIEW_TELEMETRY_AUTH_HEADER", "Authorization")
	t.Setenv("OMNIVIEW_TELEMETRY_AUTH_VALUE", "Bearer tok")
	t.Setenv("OMNIVIEW_TELEMETRY_PROFILING", "true")
	t.Setenv("OMNIVIEW_TELEMETRY_PYROSCOPE_ENDPOINT", "localhost:4040")
	t.Setenv("OMNIVIEW_PLUGIN_ID", "kubernetes")

	cfg := configFromEnv()
	assert.True(t, cfg.Enabled)
	assert.Equal(t, "localhost:4318", cfg.OTLPEndpoint)
	assert.Equal(t, "Authorization", cfg.AuthHeader)
	assert.Equal(t, "Bearer tok", cfg.AuthValue)
	assert.True(t, cfg.Profiling)
	assert.Equal(t, "localhost:4040", cfg.PyroscopeEndpoint)
	assert.Equal(t, "kubernetes", cfg.PluginID)
}

func TestConfigFromEnv_MissingEnv(t *testing.T) {
	t.Setenv("OMNIVIEW_TELEMETRY_ENABLED", "")
	t.Setenv("OMNIVIEW_PLUGIN_ID", "")
	require.NoError(t, os.Unsetenv("OMNIVIEW_TELEMETRY_ENABLED"))
	require.NoError(t, os.Unsetenv("OMNIVIEW_PLUGIN_ID"))

	cfg := configFromEnv()
	assert.False(t, cfg.Enabled)
	assert.Empty(t, cfg.PluginID)
}

func TestInitFromEnv_Disabled(t *testing.T) {
	t.Setenv("OMNIVIEW_TELEMETRY_ENABLED", "false")
	t.Setenv("OMNIVIEW_PLUGIN_ID", "test")

	provider, err := InitFromEnv()
	require.NoError(t, err)
	assert.Nil(t, provider)
}

func TestInitFromEnv_Enabled(t *testing.T) {
	t.Setenv("OMNIVIEW_TELEMETRY_ENABLED", "true")
	t.Setenv("OMNIVIEW_TELEMETRY_OTLP_ENDPOINT", "localhost:4318")
	t.Setenv("OMNIVIEW_PLUGIN_ID", "test-plugin")
	t.Setenv("OMNIVIEW_TELEMETRY_PROFILING", "false")

	provider, err := InitFromEnv()
	require.NoError(t, err)
	require.NotNil(t, provider)
	assert.NotNil(t, provider.tracerProvider)
	assert.Nil(t, provider.profiler)

	// Shutdown should be idempotent
	require.NoError(t, provider.Shutdown(t.Context()))
	require.NoError(t, provider.Shutdown(t.Context()))
}

func TestClientIDReachesTraceAndProfileCollectors(t *testing.T) {
	traceRequests := make(chan []byte, 1)
	profileNames := make(chan string, 8)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/traces":
			zr, err := gzip.NewReader(r.Body)
			if err != nil {
				http.Error(w, "trace body is not gzip", http.StatusBadRequest)
				return
			}
			body, err := io.ReadAll(zr)
			if err != nil {
				http.Error(w, "invalid trace", http.StatusBadRequest)
				return
			}
			traceRequests <- body
		case "/ingest":
			select {
			case profileNames <- r.URL.Query().Get("name"):
			default:
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	t.Setenv("OMNIVIEW_TELEMETRY_ENABLED", "true")
	t.Setenv("OMNIVIEW_TELEMETRY_CLIENT_ID", "work-laptop")
	t.Setenv("OMNIVIEW_TELEMETRY_OTLP_ENDPOINT", server.URL+"/v1/traces")
	t.Setenv("OMNIVIEW_TELEMETRY_PROFILING", "true")
	t.Setenv("OMNIVIEW_TELEMETRY_PYROSCOPE_ENDPOINT", server.URL)
	t.Setenv("PYROSCOPE_ADHOC_SERVER_ADDRESS", server.URL)
	t.Setenv("OMNIVIEW_TELEMETRY_PROTOCOL", "2")
	t.Setenv("OMNIVIEW_PLUGIN_ID", "kubernetes")
	previousProvider, previousPropagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
	defer otel.SetTracerProvider(previousProvider)
	defer otel.SetTextMapPropagator(previousPropagator)
	provider, err := InitFromEnv()
	require.NoError(t, err)
	_, span := otel.Tracer("test").Start(t.Context(), "operation")
	span.End()
	require.NoError(t, provider.Shutdown(t.Context()))

	select {
	case body := <-traceRequests:
		var request collectortrace.ExportTraceServiceRequest
		require.NoError(t, proto.Unmarshal(body, &request))
		var found bool
		for _, entry := range request.GetResourceSpans()[0].GetResource().GetAttributes() {
			if entry.GetKey() == "omniview.client.id" && entry.GetValue().GetStringValue() == "work-laptop" {
				found = true
			}
		}
		require.True(t, found, "trace client attribute not exported")
	case <-time.After(5 * time.Second):
		t.Fatal("trace was not exported")
	}
	select {
	case name := <-profileNames:
		require.Contains(t, name, "omniview_client_id=work-laptop")
	case <-time.After(5 * time.Second):
		t.Fatal("profile was not exported")
	}
}

func TestTraceExporterSendsGzipWithAuthHeader(t *testing.T) {
	type seen struct {
		encoding, auth string
	}
	got := make(chan seen, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case got <- seen{r.Header.Get("Content-Encoding"), r.Header.Get("Authorization")}:
		default:
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	exp, err := otlptracehttp.New(t.Context(), traceExporterOptions(Config{
		Protocol: MinEgressProtocol, OTLPEndpoint: server.URL + "/v1/traces", AuthHeader: "Authorization", AuthValue: "tok",
	})...)
	require.NoError(t, err)
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp, batchOptions()...))
	_, span := tp.Tracer("t").Start(t.Context(), "op")
	span.End()
	require.NoError(t, tp.Shutdown(t.Context()))
	select {
	case s := <-got:
		assert.Equal(t, "gzip", s.encoding)
		assert.Equal(t, "tok", s.auth)
	case <-time.After(5 * time.Second):
		t.Fatal("no export")
	}
}

func TestProfilerConfig(t *testing.T) {
	cfg, ok := profilerConfig(Config{PluginID: "k8s", AuthValue: "tok", PyroscopeEndpoint: "localhost:4040"}, "")
	require.True(t, ok)
	assert.Equal(t, "http://localhost:4040", cfg.ServerAddress)
	assert.Equal(t, "omniview.plugin.k8s", cfg.ApplicationName)
	assert.Equal(t, map[string]string{"Authorization": "Bearer tok"}, cfg.HTTPHeaders)
	assert.True(t, cfg.DisableGCRuns)
	assert.Equal(t, []pyroscope.ProfileType{
		pyroscope.ProfileCPU, pyroscope.ProfileAllocSpace, pyroscope.ProfileGoroutines,
	}, cfg.ProfileTypes)
}

func TestProfilerConfigRefusesNonLoopback(t *testing.T) {
	for _, ep := range []string{
		"", "profiles.example.com:4040", "https://profiles-prod-001.grafana.net",
		"http://10.0.0.5:4040", "http://localhost.evil.com", "ftp://127.0.0.1", "http://[::2]:4040",
	} {
		_, ok := profilerConfig(Config{PluginID: "k8s", PyroscopeEndpoint: ep}, "")
		assert.False(t, ok, ep)
	}
	for _, ep := range []string{"127.0.0.1:4040", "http://[::1]:4040", "http://localhost:4040/x"} {
		_, ok := profilerConfig(Config{PluginID: "k8s", PyroscopeEndpoint: ep}, "")
		assert.True(t, ok, ep)
	}
	u, err := url.Parse("http://localhost:1")
	require.NoError(t, err)
	assert.Equal(t, "localhost", u.Hostname())
}

func TestProfilingLabelsLimitedToSpanName(t *testing.T) {
	profileLabelsOn.Store(true)
	t.Cleanup(func() { profileLabelsOn.Store(false) })
	tp := sdktrace.NewTracerProvider(sdktrace.WithSampler(sdktrace.AlwaysSample()))
	lp := newSpanNameLabelProvider(tp)
	ctx, span := lp.Tracer("t").Start(t.Context(), "root-op")
	child, childSpan := lp.Tracer("t").Start(ctx, "child-op")
	defer childSpan.End()
	defer span.End()
	for _, c := range []context.Context{ctx, child} {
		labels := map[string]string{}
		pprof.ForLabels(c, func(k, v string) bool { labels[k] = v; return true })
		assert.Equal(t, map[string]string{"span_name": "root-op"}, labels)
	}
}

func TestProtocolFromEnv(t *testing.T) {
	for env, want := range map[string]int{"": 0, "1": 1, "2": 2, "3": 3, "abc": 0, "2.5": 0} {
		t.Setenv("OMNIVIEW_TELEMETRY_PROTOCOL", env)
		assert.Equal(t, want, configFromEnv().Protocol, env)
	}
}

func TestLegacyHostGetsPlainOTLPAndNoProfiler(t *testing.T) {
	encodings := make(chan string, 4)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/traces" {
			select {
			case encodings <- r.Header.Get("Content-Encoding"):
			default:
			}
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	for _, protocol := range []string{"", "1", "garbage"} {
		t.Run("protocol="+protocol, func(t *testing.T) {
			t.Setenv("OMNIVIEW_TELEMETRY_ENABLED", "true")
			t.Setenv("OMNIVIEW_TELEMETRY_PROTOCOL", protocol)
			t.Setenv("OMNIVIEW_TELEMETRY_OTLP_ENDPOINT", server.URL+"/v1/traces")
			t.Setenv("OMNIVIEW_TELEMETRY_PROFILING", "true")
			t.Setenv("OMNIVIEW_TELEMETRY_PYROSCOPE_ENDPOINT", server.URL)
			t.Setenv("OMNIVIEW_PLUGIN_ID", "kubernetes")
			previousProvider, previousPropagator := otel.GetTracerProvider(), otel.GetTextMapPropagator()
			defer otel.SetTracerProvider(previousProvider)
			defer otel.SetTextMapPropagator(previousPropagator)
			provider, err := InitFromEnv()
			require.NoError(t, err)
			assert.Nil(t, provider.profiler)
			_, span := otel.Tracer("test").Start(t.Context(), "operation")
			span.End()
			require.NoError(t, provider.Shutdown(t.Context()))
			select {
			case enc := <-encodings:
				assert.Empty(t, enc)
			case <-time.After(5 * time.Second):
				t.Fatal("trace was not exported")
			}
		})
	}
}

func TestExporterOptionsGzipOnlyFromProtocol2(t *testing.T) {
	assert.Len(t, traceExporterOptions(Config{Protocol: 1}), 1)
	assert.Len(t, traceExporterOptions(Config{Protocol: 2}), 2)
}
