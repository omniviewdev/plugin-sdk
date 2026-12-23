package signalsplugin_test

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/encoding"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// rawCodec sends bytes as they are, so that a test sends a message that no generated type makes.
type rawCodec struct{ data []byte }

func (c rawCodec) Name() string { return "proto" }

func (c rawCodec) Marshal(any) (mem.BufferSlice, error) {
	return mem.BufferSlice{mem.SliceBuffer(c.data)}, nil
}

func (rawCodec) Unmarshal(mem.BufferSlice, any) error { return nil }

var _ encoding.CodecV2 = rawCodec{}

// invokeRaw sends the bytes as the request of the method, and returns what the call says.
func invokeRaw(t testing.TB, conn *grpc.ClientConn, method string, data []byte) error {
	t.Helper()
	return conn.Invoke(t.Context(), method, struct{}{}, &struct{}{}, grpc.ForceCodecV2(rawCodec{data}),
		grpc.MaxCallSendMsgSize(64<<20))
}

func marshal(t testing.TB, m proto.Message) []byte {
	t.Helper()
	data, err := proto.Marshal(m)
	require.NoError(t, err)
	return data
}

func serveProvider(t testing.TB, provider signals.Provider) *signalsplugin.Client {
	t.Helper()
	conn := serve(t, func(s *grpc.Server) { signalsplugin.RegisterServer(s, provider) })
	return signalsplugin.NewClient(conn)
}

func TestARefusedRequestRunsNoProviderCode(t *testing.T) {
	conn := serve(t, func(s *grpc.Server) { signalsplugin.RegisterServer(s, neverCalled(t)) })

	with := func(change func(*signals.QueryRequest)) []byte {
		r := validRequest()
		change(&r)
		return marshal(t, r.ToProto())
	}
	unknownField := func(data []byte) []byte {
		return protowire.AppendVarint(protowire.AppendTag(data, 99, protowire.VarintType), 1)
	}
	query := map[string][]byte{
		"more subjects than the cap": with(func(r *signals.QueryRequest) {
			for i := range signals.MaxSubjects {
				r.Subjects = append(r.Subjects, signals.QuerySubject{
					PluginID: testPlugin, Subject: podSubject("extra-" + strconv.Itoa(i)),
				})
			}
		}),
		"more signals than the cap": with(func(r *signals.QueryRequest) {
			r.Signals = nil
			for i := range signals.MaxSignals + 1 {
				r.Signals = append(r.Signals, "signal_"+strconv.Itoa(i))
			}
		}),
		"a subject of another connection": with(func(r *signals.QueryRequest) {
			other := podSubject("api-1")
			other.Route.Connection = "staging"
			r.Subjects = []signals.QuerySubject{{PluginID: testPlugin, Subject: other}}
		}),
		"an empty connection":     with(func(r *signals.QueryRequest) { r.Connection = "" }),
		"an id that is no id":     with(func(r *signals.QueryRequest) { r.Signals = []string{"CPU usage"} }),
		"a deadline of zero":      with(func(r *signals.QueryRequest) { r.Deadline = 0 }),
		"a deadline over the cap": with(func(r *signals.QueryRequest) { r.Deadline = signals.MaxDeadline + time.Second }),
		"a read that names nothing": with(func(r *signals.QueryRequest) {
			r.Window = signals.ReadWindow{}
		}),
		"a recipe with a control character in its id": with(func(r *signals.QueryRequest) {
			recipe := signals.Recipe{ID: "a\nb", Evaluator: "beta", Expression: "x"}
			r.Recipes = []signals.Recipe{recipe}
		}),
		"a field that this version does not know": unknownField(with(func(*signals.QueryRequest) {})),
		"a message that is cut short":             with(func(*signals.QueryRequest) {})[:20],
	}
	for name, data := range query {
		t.Run("query/"+name, func(t *testing.T) {
			err := invokeRaw(t, conn, signalspb.SignalsPlugin_Query_FullMethodName, data)
			require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
		})
	}

	describe := map[string][]byte{
		"an empty connection": marshal(t, &signalspb.DescribeRequest{}),
		"a connection over its cap": marshal(t, &signalspb.DescribeRequest{
			Connection: strings.Repeat("c", signals.MaxIDBytes+1),
		}),
		"a field that this version does not know": unknownField(marshal(t, validDescribe().ToProto())),
	}
	for name, data := range describe {
		t.Run("describe/"+name, func(t *testing.T) {
			err := invokeRaw(t, conn, signalspb.SignalsPlugin_Describe_FullMethodName, data)
			require.Equal(t, codes.InvalidArgument, status.Code(err), "%v", err)
		})
	}
}

// gRPC refuses a message over the cap of its method from the length that it announces, before it reads or allocates
// for it. The cap is the 5 MiB of the signals wire and not the 32 MiB that the SDK's server allows every other service.
// A message of exactly the cap is read, and refused by admission for what it holds.
//
// It is skipped under the race detector. When gRPC refuses a message from its announced length it writes the status
// from a goroutine of its own while the handler goroutine of the stream is setting the stream's context, and the
// detector reports that pair (transport.Stream.Context against ServerStream.SetContext, and the stats handler's read of
// the same context). It is a race in gRPC's transport, it happens for a message over any cap, the 32 MiB one included,
// and it is not in this package.
func TestARequestOverTheWireCapIsRefusedByGRPCBeforeItIsRead(t *testing.T) {
	if raceDetector {
		t.Skip("gRPC's transport races with itself when it refuses a message from its announced length")
	}
	conn := serve(t, func(s *grpc.Server) { signalsplugin.RegisterServer(s, neverCalled(t)) })
	padded := func(size int) []byte {
		const unknown = 99
		// The tag of the field is two bytes and the length of the fill is a varint of four.
		fill := size - 2 - 4
		head := protowire.AppendTag(nil, unknown, protowire.BytesType)
		head = protowire.AppendVarint(head, uint64(fill))
		return append(head, make([]byte, fill)...)
	}
	methods := []string{
		signalspb.SignalsPlugin_Query_FullMethodName, signalspb.SignalsPlugin_Describe_FullMethodName,
		signalspb.SignalsPlugin_Configure_FullMethodName,
	}
	for _, method := range methods {
		at := padded(signals.MaxWireMessageBytes)
		require.Len(t, at, signals.MaxWireMessageBytes)
		err := invokeRaw(t, conn, method, at)
		require.Equal(t, codes.InvalidArgument, status.Code(err), "at the cap it is read, and refused by admission: %v", err)
		for _, size := range []int{signals.MaxWireMessageBytes + 1, 20 << 20} {
			err = invokeRaw(t, conn, method, padded(size))
			require.Equal(t, codes.ResourceExhausted, status.Code(err), "%d bytes: %v", size, err)
		}
	}
}

func TestARefusalOfARequestHoldsNoByteOfIt(t *testing.T) {
	conn := serve(t, func(s *grpc.Server) { signalsplugin.RegisterServer(s, neverCalled(t)) })
	const hostile = "HOSTILE-SENTINEL"
	r := validRequest()
	r.Connection = hostile + "\x00"
	err := invokeRaw(t, conn, signalspb.SignalsPlugin_Query_FullMethodName, marshal(t, r.ToProto()))
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	require.NotContains(t, status.Convert(err).Message(), hostile)

	r = validRequest()
	r.Signals = []string{hostile}
	err = invokeRaw(t, conn, signalspb.SignalsPlugin_Query_FullMethodName, marshal(t, r.ToProto()))
	require.Equal(t, codes.InvalidArgument, status.Code(err))
	require.NotContains(t, status.Convert(err).Message(), hostile)
}

func TestTheDeadlineOfTheRequestIsTheProvidersDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var allowed time.Duration
		provider := &fake{t: t, query: func(ctx context.Context, _ signals.QueryRequest) (signals.QueryResponse, error) {
			deadline, ok := ctx.Deadline()
			require.True(t, ok, "the provider's context has a deadline")
			allowed = deadline.Sub(start)
			<-ctx.Done()
			return signals.QueryResponse{}, ctx.Err()
		}}
		request := validRequest()
		request.Deadline = 7 * time.Second
		_, err := signalsplugin.NewServer(provider).Query(t.Context(), request.ToProto())
		require.Equal(t, 7*time.Second, allowed)
		require.Equal(t, 7*time.Second, time.Since(start), "the provider was held to its deadline and no longer")
		require.Equal(t, codes.DeadlineExceeded, status.Code(err), "a deadline that ran out is the host's deadline class")
	})
}

func TestACallerThatIsGoneEndsTheProvidersContextBeforeTheDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		provider := &fake{t: t, query: func(ctx context.Context, _ signals.QueryRequest) (signals.QueryResponse, error) {
			<-ctx.Done()
			return signals.QueryResponse{}, ctx.Err()
		}}
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(time.Second, cancel)
		_, err := signalsplugin.NewServer(provider).Query(ctx, validRequest().ToProto())
		require.Equal(t, codes.Canceled, status.Code(err))
		require.Equal(t, time.Second, time.Since(start))
	})
}

func TestCancelReachesTheProvider(t *testing.T) {
	started := make(chan struct{})
	seen := make(chan error, 1)
	client := serveProvider(t, &fake{t: t, query: func(
		ctx context.Context, _ signals.QueryRequest,
	) (signals.QueryResponse, error) {
		close(started)
		<-ctx.Done()
		seen <- ctx.Err()
		return signals.QueryResponse{}, ctx.Err()
	}})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		_, err := client.Query(ctx, validRequest())
		done <- err
	}()
	<-started
	cancel()
	require.ErrorIs(t, <-seen, context.Canceled, "the provider's context ended with the caller's")
	require.Equal(t, codes.Canceled, status.Code(<-done))
}

func TestAnInvalidAnswerIsTheProvidersInternalError(t *testing.T) {
	invalid := numericResponse(t, 4)
	invalid.Frames[0].Fields[1].Numbers[1] = math.NaN()
	client := serveProvider(t, &fake{t: t,
		query: func(context.Context, signals.QueryRequest) (signals.QueryResponse, error) { return invalid, nil },
	})
	response, err := client.Query(t.Context(), validRequest())
	require.Equal(t, codes.Internal, status.Code(err), "%v", err)
	require.Empty(t, response.Frames, "no frame reaches the host")
	require.NotContains(t, status.Convert(err).Message(), "NaN")
}

// textCases are answers that hold one text of each kind that a provider returns, with a character that the text rule
// refuses in it. Each is an answer that the provider must not get across, whichever side checks it.
func textCases(t testing.TB) map[string]func(bad string) (signals.Catalog, signals.QueryResponse) {
	t.Helper()
	catalog := func(change func(*signals.Catalog, string)) func(string) (signals.Catalog, signals.QueryResponse) {
		return func(bad string) (signals.Catalog, signals.QueryResponse) {
			c := validCatalog()
			change(&c, bad)
			return c, signals.QueryResponse{}
		}
	}
	response := func(change func(*signals.QueryResponse, string)) func(string) (signals.Catalog, signals.QueryResponse) {
		return func(bad string) (signals.Catalog, signals.QueryResponse) {
			r := seriesResponse(t)
			change(&r, bad)
			return validCatalog(), r
		}
	}
	value := func(r *signals.QueryResponse) *signals.Field { return &r.Frames[0].Fields[1] }
	return map[string]func(string) (signals.Catalog, signals.QueryResponse){
		"the display name of a signal": catalog(func(c *signals.Catalog, s string) { c.Descriptors[0].Display = "cpu " + s }),
		"the epoch of a catalog":       catalog(func(c *signals.Catalog, s string) { c.Epoch = "e" + s }),
		"a text of the source of a signal": catalog(func(c *signals.Catalog, s string) {
			c.Descriptors[0].Source.ProviderID = "p" + s
		}),
		"a target of a signal": catalog(func(c *signals.Catalog, s string) {
			c.Descriptors[0].Applies.Targets[0].Type = "core/v1/Pod" + s
		}),
		"the name of a field":         response(func(r *signals.QueryResponse, s string) { value(r).Name = "cpu_usage" + s }),
		"the display name of a field": response(func(r *signals.QueryResponse, s string) { value(r).Display = "CPU " + s }),
		"the key of a label": response(func(r *signals.QueryResponse, s string) {
			value(r).Labels[0].Key = "pod" + s
		}),
		"the value of a label": response(func(r *signals.QueryResponse, s string) {
			value(r).Labels[0].Value = "api" + s
		}),
		"a text of the source of a frame": response(func(r *signals.QueryResponse, s string) {
			r.Frames[0].Meta.Source.ConnectionID = "prod" + s
		}),
		"the plugin id of a subject": response(func(r *signals.QueryResponse, s string) {
			r.Frames[0].Meta.Subjects[0].PluginID = "kubernetes" + s
		}),
		"the cursor of a response": response(func(r *signals.QueryResponse, s string) { r.NextCursor = "c" + s }),
		"the message of a frame": response(func(r *signals.QueryResponse, s string) {
			*r = signals.QueryResponse{Frames: []signals.Frame{signals.NoData(signals.KindSeries, signals.StatusFailed, "")}}
			r.Frames[0].Meta.Message = "gone" + s
		}),
	}
}

func badTexts() []string {
	return []string{"\x00", "\n", "\x1b[2J", "\u202e", "\u200b", "\u2028", "\ufeff"}
}

func TestTextThatBreaksTheRuleIsTheProvidersInternalErrorAndNeverCrossesTheWire(t *testing.T) {
	for name, build := range textCases(t) {
		t.Run(name, func(t *testing.T) {
			for _, bad := range badTexts() {
				catalog, response := build(bad)
				client := serveProvider(t, &fake{t: t,
					describe: func(context.Context, signals.DescribeRequest) (signals.Catalog, error) { return catalog, nil },
					query:    func(context.Context, signals.QueryRequest) (signals.QueryResponse, error) { return response, nil },
				})
				gotCatalog, describeErr := client.Describe(t.Context(), validDescribe())
				gotResponse, queryErr := client.Query(t.Context(), validRequest())
				// Each case changes the catalog or the response, so one of the two calls is the refused one, and the
				// other is the one that answered with a valid value.
				refused := describeErr
				if refused == nil {
					refused = queryErr
				}
				require.Error(t, refused, "%q", bad)
				require.Equal(t, codes.Internal, status.Code(refused), "%q: %v", bad, refused)
				message := status.Convert(refused).Message()
				require.NotContains(t, message, bad)
				require.NotContains(t, message, "cpu")
				if describeErr != nil {
					require.Empty(t, gotCatalog.Descriptors)
				}
				if queryErr != nil {
					require.Empty(t, gotResponse.Frames)
				}
			}
		})
	}
}

func TestATypedProviderErrorKeepsItsCode(t *testing.T) {
	secret := errors.New("token=abc123 /home/user/.kube/config")
	cases := []struct {
		name string
		err  error
		code codes.Code
		kind signals.ProviderErrorKind
	}{
		{"unsupported", signals.Unsupported(secret), codes.Unimplemented, signals.FailUnsupported},
		{"not found", signals.NotFound(secret), codes.NotFound, signals.FailNotFound},
		{"invalid", signals.Invalid(secret), codes.InvalidArgument, signals.FailInvalid},
		{"unavailable", signals.Unavailable(secret), codes.Unavailable, signals.FailUnavailable},
		{"deadline", signals.DeadlineExceeded(secret), codes.DeadlineExceeded, signals.FailDeadline},
		{"too large", signals.TooLarge(secret), codes.ResourceExhausted, signals.FailTooLarge},
		{"denied", signals.Denied(secret), codes.PermissionDenied, signals.FailDenied},
		{"a typed error that is wrapped", errors.Join(errors.New("reading"), signals.Unavailable(secret)),
			codes.Unavailable, signals.FailUnavailable},
		{"an error that is not typed", secret, codes.Internal, signals.FailInternal},
		{"a context that ran out", context.DeadlineExceeded, codes.DeadlineExceeded, signals.FailDeadline},
		{"a context that was canceled", context.Canceled, codes.Canceled, signals.FailCanceled},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			client := serveProvider(t, &fake{t: t,
				describe: func(context.Context, signals.DescribeRequest) (signals.Catalog, error) {
					return signals.Catalog{}, tc.err
				},
				query: func(context.Context, signals.QueryRequest) (signals.QueryResponse, error) {
					return signals.QueryResponse{}, tc.err
				},
			})
			_, describeErr := client.Describe(t.Context(), validDescribe())
			_, queryErr := client.Query(t.Context(), validRequest())
			for _, err := range []error{describeErr, queryErr} {
				require.Equal(t, tc.code, status.Code(err), "%v", err)
				message := status.Convert(err).Message()
				require.Equal(t, tc.kind.Sentence(), message, "the host-visible message is the SDK's sentence")
				require.NotContains(t, message, "abc123")
				require.NotContains(t, message, ".kube")
			}
		})
	}
}

func TestAProviderWithoutAStreamIsUnimplemented(t *testing.T) {
	conn := serve(t, func(s *grpc.Server) { signalsplugin.RegisterServer(s, neverCalled(t)) })
	stream, err := signalspb.NewSignalsPluginClient(conn).Open(t.Context())
	require.NoError(t, err)
	_, err = stream.Recv()
	require.Equal(t, codes.Unimplemented, status.Code(err), "the host reads that as unsupported")
}

func TestAFakeProviderAnswersDescribeAndQueryThroughGRPCWithTheFramesItBuilt(t *testing.T) {
	catalog := validCatalog()
	numeric := numericResponse(t, 6)
	series := seriesResponse(t)
	client := serveProvider(t, &fake{t: t,
		describe: func(_ context.Context, r signals.DescribeRequest) (signals.Catalog, error) {
			require.Equal(t, validDescribe(), r)
			return catalog, nil
		},
		query: func(_ context.Context, r signals.QueryRequest) (signals.QueryResponse, error) {
			if r.Window.Range != nil {
				return series, nil
			}
			return numeric, nil
		},
	})

	got, err := client.Describe(t.Context(), validDescribe())
	require.NoError(t, err)
	require.Equal(t, catalog, got)

	request := validRequest()
	gotNumeric, err := client.Query(t.Context(), request)
	require.NoError(t, err)
	require.Equal(t, numeric, gotNumeric)

	request.Window = signals.ReadWindow{
		Range: &signals.Window{From: testStart, To: testStart + 165_000_000, Step: 15_000_000},
	}
	gotSeries, err := client.Query(t.Context(), request)
	require.NoError(t, err)
	require.Equal(t, series, gotSeries)
	require.Equal(t, "next-1", gotSeries.NextCursor)
}
