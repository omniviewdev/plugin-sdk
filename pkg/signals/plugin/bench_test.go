package signalsplugin_test

import (
	"context"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/sdk"
	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
)

// BenchmarkQueryRoundTrip is the cost of one Query for a numeric frame of 256 rows: called in the process, and over a
// loopback connection through the server (admission, validation of the answer) and the client (admission, decoding and
// validation). The difference is what the transport adds. The numbers are for the container run and never asserted.
func BenchmarkQueryRoundTrip(b *testing.B) {
	response := numericResponse(b, signals.MaxSubjects)
	provider := &fake{t: b, query: func(context.Context, signals.QueryRequest) (signals.QueryResponse, error) {
		return response, nil
	}}
	request := validRequest()

	b.Run("in-process", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if _, err := provider.Query(b.Context(), request); err != nil {
				b.Fatal(err)
			}
		}
	})

	b.Run("loopback", func(b *testing.B) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		require.NoError(b, err)
		server := sdk.GRPCServerFactoryWithLogger(logging.NewNop(), nil)
		signalsplugin.RegisterServer(server, provider)
		go func() { _ = server.Serve(listener) }()
		conn, err := grpc.NewClient(listener.Addr().String(),
			append(sdk.GRPCDialOptionsWithLogger(logging.NewNop()), grpc.WithTransportCredentials(insecure.NewCredentials()))...)
		require.NoError(b, err)
		b.Cleanup(func() { _ = conn.Close(); server.Stop() })
		client := signalsplugin.NewClient(conn)
		_, err = client.Query(b.Context(), request)
		require.NoError(b, err)
		b.ReportAllocs()
		b.ResetTimer()
		for b.Loop() {
			if _, err := client.Query(b.Context(), request); err != nil {
				b.Fatal(err)
			}
		}
	})
}
