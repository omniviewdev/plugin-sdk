package lifecycle

import (
	"context"
	"errors"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/live"
	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/privacy"
	lifecyclepb "github.com/omniviewdev/plugin-sdk/proto/v1/lifecycle"
)

// SetTelemetryConfig applies the host's telemetry settings to this process.
// A server with no Telemetry state answers Unimplemented, as an older plugin
// does, so the host treats it as legacy.
func (s *Server) SetTelemetryConfig(
	_ context.Context, req *lifecyclepb.TelemetryConfig,
) (*lifecyclepb.TelemetryConfigAck, error) {
	if s.Telemetry == nil {
		return nil, status.Error(codes.Unimplemented, "Telemetry settings are not supported.")
	}
	cfg, err := TelemetryConfigFromProto(req)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	gen, applied, err := s.Telemetry.Apply(cfg, req.GetPseudonymKey())
	if err != nil {
		if errors.Is(err, live.ErrInvalidConfig) {
			return nil, status.Error(codes.InvalidArgument, err.Error())
		}
		return nil, status.Error(codes.Internal, "Telemetry settings could not be applied.")
	}
	if applied {
		s.flight.apply(s.Telemetry, cfg, req.GetFlight())
	}
	return &lifecyclepb.TelemetryConfigAck{
		AppliedGeneration: gen,
		Capabilities: []string{
			live.CapabilityV2, live.CapabilityExemplars, live.CapabilityExpHistogram,
			"telemetry.flight.v1", "telemetry.ref.v1",
		},
	}, nil
}

// SetTelemetryConfig sends the host's telemetry settings. Older plugins return
// codes.Unimplemented.
func (c *Client) SetTelemetryConfig(
	ctx context.Context, cfg *lifecyclepb.TelemetryConfig,
) (*lifecyclepb.TelemetryConfigAck, error) {
	if c == nil || c.client == nil {
		return nil, errors.New("lifecycle client not initialized")
	}
	return c.client.SetTelemetryConfig(ctx, cfg)
}

func levelFromProto(l lifecyclepb.TelemetryLevel) (privacy.Level, bool) {
	switch l {
	case lifecyclepb.TelemetryLevel_TELEMETRY_LEVEL_OFF:
		return privacy.LevelOff, true
	case lifecyclepb.TelemetryLevel_TELEMETRY_LEVEL_LOCAL:
		return privacy.LevelLocal, true
	case lifecyclepb.TelemetryLevel_TELEMETRY_LEVEL_CRASH:
		return privacy.LevelCrash, true
	case lifecyclepb.TelemetryLevel_TELEMETRY_LEVEL_ERROR:
		return privacy.LevelError, true
	case lifecyclepb.TelemetryLevel_TELEMETRY_LEVEL_ALL:
		return privacy.LevelAll, true
	case lifecyclepb.TelemetryLevel_TELEMETRY_LEVEL_UNSPECIFIED:
		return "", false
	default:
		return "", false
	}
}

func logLevelFromProto(l lifecyclepb.TelemetryLogLevel) (live.LogLevel, bool) {
	switch l {
	case lifecyclepb.TelemetryLogLevel_TELEMETRY_LOG_LEVEL_UNSPECIFIED:
		return live.LogLevelDefault, true
	case lifecyclepb.TelemetryLogLevel_TELEMETRY_LOG_LEVEL_DEBUG:
		return live.LogLevelDebug, true
	case lifecyclepb.TelemetryLogLevel_TELEMETRY_LOG_LEVEL_INFO:
		return live.LogLevelInfo, true
	case lifecyclepb.TelemetryLogLevel_TELEMETRY_LOG_LEVEL_WARN:
		return live.LogLevelWarn, true
	case lifecyclepb.TelemetryLogLevel_TELEMETRY_LOG_LEVEL_ERROR:
		return live.LogLevelError, true
	default:
		return "", false
	}
}

func profilingModeFromProto(m lifecyclepb.TelemetryProfilingMode) (live.ProfilingMode, bool) {
	switch m {
	case lifecyclepb.TelemetryProfilingMode_TELEMETRY_PROFILING_MODE_UNSPECIFIED,
		lifecyclepb.TelemetryProfilingMode_TELEMETRY_PROFILING_MODE_OFF:
		return live.ProfilingOff, true
	case lifecyclepb.TelemetryProfilingMode_TELEMETRY_PROFILING_MODE_COHORT:
		return live.ProfilingCohort, true
	case lifecyclepb.TelemetryProfilingMode_TELEMETRY_PROFILING_MODE_WINDOW:
		return live.ProfilingWindow, true
	default:
		return "", false
	}
}

var errUnknownTelemetryValue = errors.New("unknown telemetry setting")

// TelemetryConfigFromProto converts the wire config, without its key. An
// unspecified or unknown level is an error, so a host bug never reads as a
// level; unknown log levels and profiling modes are errors too.
func TelemetryConfigFromProto(req *lifecyclepb.TelemetryConfig) (live.Config, error) {
	level, ok := levelFromProto(req.GetLevel())
	if !ok {
		return live.Config{}, errUnknownTelemetryValue
	}
	logLevel, ok := logLevelFromProto(req.GetLogLevel())
	if !ok {
		return live.Config{}, errUnknownTelemetryValue
	}
	mode, ok := profilingModeFromProto(req.GetProfiling().GetMode())
	if !ok {
		return live.Config{}, errUnknownTelemetryValue
	}
	prof := live.Profiling{
		Mode:         mode,
		MutexBlock:   req.GetProfiling().GetMutexBlock(),
		SpanIDLabels: req.GetProfiling().GetSpanIdLabels(),
	}
	if ms := req.GetProfiling().GetDeadlineUnixMs(); ms > 0 {
		prof.Deadline = time.UnixMilli(ms)
	}
	sampling := req.GetSampling()
	return live.Config{
		Generation: req.GetGeneration(),
		Level:      level,
		Sampling: live.Sampling{
			RootRatePerName: sampling.GetRootRatePerName(),
			SlowThreshold:   time.Duration(sampling.GetSlowThresholdMs()) * time.Millisecond,
			KeepErrors:      sampling.GetKeepErrors(),
		},
		LogLevel:          logLevel,
		Profiling:         prof,
		DiagMetricBudget:  req.GetDiagMetricBudget(),
		DiagSchemaVersion: req.GetDiagSchemaVersion(),
	}, nil
}
