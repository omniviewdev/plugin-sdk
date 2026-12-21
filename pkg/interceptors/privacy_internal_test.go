package interceptors

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/log/logtest"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
	hostpb "github.com/omniviewdev/plugin-sdk/proto/v1/hostconnections"
)

const privacySecret = "kubeconfig=/home/alice/.kube/acme-prod"

type secretPanic struct{ detail string }

func recordingLogger(level logging.Level) (logging.Logger, *logtest.RecordingSink) {
	sink := &logtest.RecordingSink{}
	return logging.New(logging.Config{
		Name:    "test",
		Level:   logging.NewLevelController(level),
		Backend: logging.NewSinkBackend(sink),
	}), sink
}

// recordText renders every field value of a record, errors included.
func recordText(r logging.Record) string {
	var b strings.Builder
	b.WriteString(r.Message)
	for _, f := range r.Fields {
		fmt.Fprintf(&b, " %s=%v", f.Key, f.Value)
	}
	return b.String()
}

func fieldValue(r logging.Record, key string) any {
	for _, f := range r.Fields {
		if f.Key == key {
			return f.Value
		}
	}
	return nil
}

// assertNoSecretAboveDebug fails when a record above Debug holds privacySecret
// and reports whether a Debug record held it.
func assertNoSecretAboveDebug(t *testing.T, sink *logtest.RecordingSink) bool {
	t.Helper()
	atDebug := false
	for _, r := range sink.Records() {
		text := recordText(r)
		if !strings.Contains(text, privacySecret) {
			continue
		}
		if r.Level > logging.LevelDebug {
			t.Fatalf("%s record leaks the secret: %s", r.Level, text)
		}
		atDebug = true
	}
	return atDebug
}

func errorRecord(t *testing.T, sink *logtest.RecordingSink) logging.Record {
	t.Helper()
	for _, r := range sink.Records() {
		if r.Level == logging.LevelError {
			return r
		}
	}
	t.Fatalf("no Error record: %v", sink.Records())
	return logging.Record{}
}

func TestLoggingErrorLineCarriesClassNotText(t *testing.T) {
	for _, tc := range []struct {
		name, errorType, code string
		err                   error
	}{
		{"grpc status", "NotFound", "NotFound", status.Error(codes.NotFound, privacySecret)},
		{"plain error", "*errors.errorString", "Unknown", fmt.Errorf("wrap: %w", errors.New(privacySecret))},
		{"canceled", "canceled", "Unknown", fmt.Errorf("%s: %w", privacySecret, context.Canceled)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log, sink := recordingLogger(logging.LevelDebug)
			unary := UnaryLogging(log)
			_, err := unary(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/svc/M"},
				func(context.Context, any) (any, error) { return nil, tc.err })
			require.Error(t, err)
			stream := StreamLogging(log)
			err = stream(nil, &mockServerStream{ctx: context.Background()}, &grpc.StreamServerInfo{FullMethod: "/svc/S"},
				func(any, grpc.ServerStream) error { return tc.err })
			require.Error(t, err)

			assert.True(t, assertNoSecretAboveDebug(t, sink), "Debug keeps the detail")
			r := errorRecord(t, sink)
			assert.Equal(t, tc.errorType, fieldValue(r, "error.type"))
			assert.Equal(t, tc.code, fieldValue(r, "grpc_code"))
			assert.Nil(t, fieldValue(r, "error"))
		})
	}
}

func TestUnaryLoggingOmitsDelegationPayloadsEvenAtDebug(t *testing.T) {
	input := &resourcepb.ActionInput{Action: "private-action", DelegationToken: []byte(privacySecret)}
	for method, request := range map[string]any{
		resourcepb.ResourceProvider_Call_FullMethodName: &resourcepb.Request{
			Operation: &resourcepb.Request_Action{Action: input},
		},
		hostpb.HostConnections_Call_FullMethodName: &hostpb.CallRequest{
			OwnerPlugin: "private-owner", DelegationToken: []byte(privacySecret),
		},
	} {
		log, sink := recordingLogger(logging.LevelDebug)
		for _, outcome := range []error{nil, status.Error(codes.PermissionDenied, "not active")} {
			_, _ = UnaryLogging(log)(t.Context(), request, &grpc.UnaryServerInfo{FullMethod: method},
				func(context.Context, any) (any, error) { return nil, outcome })
		}
		require.NotEmpty(t, sink.Records())
		for _, record := range sink.Records() {
			text := recordText(record)
			require.Contains(t, text, method)
			require.NotContains(t, text, privacySecret)
			require.NotContains(t, text, "private-action")
			require.NotContains(t, text, "private-owner")
			for _, field := range record.Fields {
				require.NotEqual(t, request, field.Value)
			}
		}
	}
}

func TestLoggingAtInfoDropsErrorText(t *testing.T) {
	log, sink := recordingLogger(logging.LevelInfo)
	_, _ = UnaryLogging(log)(context.Background(), nil, &grpc.UnaryServerInfo{FullMethod: "/svc/M"},
		func(context.Context, any) (any, error) { return nil, errors.New(privacySecret) })
	require.NotEmpty(t, sink.Records())
	assert.False(t, assertNoSecretAboveDebug(t, sink))
}

func TestPluginContextDecodeErrorLogsNoData(t *testing.T) {
	previous := logging.Default()
	log, sink := recordingLogger(logging.LevelDebug)
	logging.SetDefault(log)
	t.Cleanup(func() { logging.SetDefault(previous) })

	ctx := ctxWithMD(mdKeyRequestID, "req-1", mdKeyConnectionID, "conn-1",
		mdKeyConnectionData, `{"token":"`+privacySecret)
	_, err := UnaryPluginContext()(ctx, nil, &grpc.UnaryServerInfo{FullMethod: "/svc/M"},
		func(context.Context, any) (any, error) { return struct{}{}, nil })
	require.NoError(t, err)
	err = StreamPluginContext()(nil, &mockServerStream{ctx: ctx}, &grpc.StreamServerInfo{FullMethod: "/svc/S"},
		func(any, grpc.ServerStream) error { return nil })
	require.NoError(t, err)

	assertNoSecretAboveDebug(t, sink)
	r := errorRecord(t, sink)
	assert.Equal(t, "*json.SyntaxError", fieldValue(r, "error.type"))
	assert.NotContains(t, recordText(r), "token")
}

func panickingHandler(context.Context, any) (any, error) {
	panic(secretPanic{detail: privacySecret})
}

func TestPanicRecoveryErrorLineCarriesSummaryOnly(t *testing.T) {
	log, sink := recordingLogger(logging.LevelDebug)
	recovery := UnaryPanicRecovery(log)
	info := &grpc.UnaryServerInfo{FullMethod: "/svc/M"}
	_, err := recovery(context.Background(), nil, info, panickingHandler)
	require.Equal(t, codes.Internal, status.Code(err))
	_, err = recovery(context.Background(), nil, info, panickingHandler)
	require.Equal(t, codes.Internal, status.Code(err))

	assert.True(t, assertNoSecretAboveDebug(t, sink), "Debug keeps the detail")
	var errorRecords []logging.Record
	for _, r := range sink.Records() {
		if r.Level == logging.LevelError {
			errorRecords = append(errorRecords, r)
		}
	}
	require.Len(t, errorRecords, 2)
	r := errorRecords[0]
	assert.Equal(t, "interceptors.secretPanic", fieldValue(r, "panic_type"))
	frames, ok := fieldValue(r, "panic_frames").(string)
	require.True(t, ok)
	assert.True(t, strings.HasPrefix(frames,
		"github.com/omniviewdev/plugin-sdk/pkg/interceptors.panickingHandler"), frames)
	assert.NotContains(t, frames, ".go:", "no file paths")
	assert.NotContains(t, frames, "runtime.", "no runtime frames")
	assert.Nil(t, fieldValue(r, "stack"))
	assert.Nil(t, fieldValue(r, "panic"))
	fingerprint, ok := fieldValue(r, "panic_fingerprint").(string)
	require.True(t, ok)
	assert.Len(t, fingerprint, 16)
	assert.Equal(t, fingerprint, fieldValue(errorRecords[1], "panic_fingerprint"), "same crash, same fingerprint")
}

func TestStreamPanicRecoveryErrorLineCarriesSummaryOnly(t *testing.T) {
	log, sink := recordingLogger(logging.LevelInfo)
	err := StreamPanicRecovery(log)(nil, &mockServerStream{ctx: context.Background()},
		&grpc.StreamServerInfo{FullMethod: "/svc/S"}, func(any, grpc.ServerStream) error {
			items := strings.Fields("")
			_ = items[len(privacySecret)] // An index out of range: a runtime panic.
			return nil
		})
	require.Equal(t, codes.Internal, status.Code(err))
	assert.False(t, assertNoSecretAboveDebug(t, sink))
	r := errorRecord(t, sink)
	assert.NotEmpty(t, fieldValue(r, "panic_fingerprint"))
	assert.Contains(t, fieldValue(r, "panic_frames"), "TestStreamPanicRecoveryErrorLineCarriesSummaryOnly")
}
