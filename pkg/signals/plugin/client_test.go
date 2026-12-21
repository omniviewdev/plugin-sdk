package signalsplugin_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalsplugin "github.com/omniviewdev/plugin-sdk/pkg/signals/plugin"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

func clientOf(t testing.TB, r *rogue) *signalsplugin.Client {
	t.Helper()
	return signalsplugin.NewClient(serveRogue(t, r))
}

func TestAnAnswerOverTheCapIsRefusedByTheClient(t *testing.T) {
	client := clientOf(t, &rogue{
		query: func(context.Context, *signalspb.QueryRequest) (*signalspb.QueryResponse, error) {
			return &signalspb.QueryResponse{NextCursor: strings.Repeat("c", signals.MaxWireMessageBytes+1)}, nil
		},
		describe: func(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
			return &signalspb.Catalog{Epoch: strings.Repeat("e", signals.MaxWireMessageBytes+1)}, nil
		},
	})
	_, err := client.Query(t.Context(), validRequest())
	require.Equal(t, codes.ResourceExhausted, status.Code(err), "the host reads that as too large: %v", err)
	require.Equal(t, signals.FailTooLarge.Sentence(), status.Convert(err).Message())
	_, err = client.Describe(t.Context(), validDescribe())
	require.Equal(t, codes.ResourceExhausted, status.Code(err), "%v", err)
}

// An answer that is within what gRPC receives and over a cap of the wire is refused before it is decoded.
func TestAnAnswerThatBreaksACapOfTheWireIsRefusedByTheClientAndNeverReadAsAMessage(t *testing.T) {
	client := clientOf(t, &rogue{
		query: func(context.Context, *signalspb.QueryRequest) (*signalspb.QueryResponse, error) {
			return &signalspb.QueryResponse{NextCursor: strings.Repeat("c", signals.MaxCursorBytes+1)}, nil
		},
		describe: func(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
			descriptors := make([]*signalspb.SignalDescriptor, signals.MaxDescriptors+1)
			for i := range descriptors {
				descriptors[i] = &signalspb.SignalDescriptor{}
			}
			return &signalspb.Catalog{Descriptors: descriptors}, nil
		},
	})
	response, err := client.Query(t.Context(), validRequest())
	require.Equal(t, codes.Internal, status.Code(err), "%v", err)
	require.Empty(t, response.Frames)
	require.Contains(t, status.Convert(err).Message(), string(signals.RuleWire))
	catalog, err := client.Describe(t.Context(), validDescribe())
	require.Equal(t, codes.Internal, status.Code(err), "%v", err)
	require.Empty(t, catalog.Descriptors)
}

func TestTextThatBreaksTheRuleIsRefusedByTheClientWhoeverSentIt(t *testing.T) {
	for name, build := range textCases(t) {
		t.Run(name, func(t *testing.T) {
			for _, bad := range badTexts() {
				catalog, response := build(bad)
				client := clientOf(t, &rogue{
					describe: func(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
						return catalog.ToProto(), nil
					},
					query: func(context.Context, *signalspb.QueryRequest) (*signalspb.QueryResponse, error) {
						return response.ToProto(), nil
					},
				})
				gotCatalog, describeErr := client.Describe(t.Context(), validDescribe())
				gotResponse, queryErr := client.Query(t.Context(), validRequest())
				refused := describeErr
				if refused == nil {
					refused = queryErr
				}
				require.Error(t, refused, "%q", bad)
				require.Equal(t, codes.Internal, status.Code(refused), "%q: %v", bad, refused)
				message := status.Convert(refused).Message()
				require.NotContains(t, message, bad, "an error never echoes what the provider sent")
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

func TestAStatusOfAPluginIsKeptAsItsCodeAndTheSentenceOfTheSDK(t *testing.T) {
	const secret = "token=abc123 at /home/user/.config"
	for _, tc := range []struct {
		code codes.Code
		kind signals.ProviderErrorKind
	}{
		{codes.Unimplemented, signals.FailUnsupported},
		{codes.NotFound, signals.FailNotFound},
		{codes.InvalidArgument, signals.FailInvalid},
		{codes.Unavailable, signals.FailUnavailable},
		{codes.DeadlineExceeded, signals.FailDeadline},
		{codes.ResourceExhausted, signals.FailTooLarge},
		{codes.Canceled, signals.FailCanceled},
		{codes.Internal, signals.FailInternal},
		{codes.PermissionDenied, signals.FailInternal},
		{codes.Unauthenticated, signals.FailInternal},
		{codes.FailedPrecondition, signals.FailInternal},
		{codes.Unknown, signals.FailInternal},
	} {
		code, kind := tc.code, tc.kind
		t.Run(code.String(), func(t *testing.T) {
			client := clientOf(t, &rogue{
				query: func(context.Context, *signalspb.QueryRequest) (*signalspb.QueryResponse, error) {
					return nil, status.Error(code, secret)
				},
				describe: func(context.Context, *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
					return nil, status.Error(code, secret)
				},
			})
			_, queryErr := client.Query(t.Context(), validRequest())
			_, describeErr := client.Describe(t.Context(), validDescribe())
			for _, err := range []error{queryErr, describeErr} {
				require.Equal(t, code, status.Code(err), "the code is what the host reads")
				require.Equal(t, kind.Sentence(), status.Convert(err).Message())
				require.Empty(t, status.Convert(err).Details(), "no detail of the plugin's is kept")
			}
		})
	}
}

func TestTheClientRefusesARequestThatBreaksACapAndSendsNothing(t *testing.T) {
	client := clientOf(t, &rogue{query: func(context.Context, *signalspb.QueryRequest) (*signalspb.QueryResponse, error) {
		t.Error("a request that Validate refuses was sent")
		return &signalspb.QueryResponse{}, nil
	}})
	request := validRequest()
	request.Connection = ""
	_, err := client.Query(t.Context(), request)
	require.Equal(t, codes.InvalidArgument, status.Code(err))
}

// fieldsSet returns the name of every field that is set in the message, and in the messages inside it, as the message
// and the field: QueryRequest.deadline_ns.
func fieldsSet(m protoreflect.Message, into map[string]bool) {
	m.Range(func(fd protoreflect.FieldDescriptor, v protoreflect.Value) bool {
		into[string(fd.ContainingMessage().Name())+"."+string(fd.Name())] = true
		switch {
		case fd.IsList() && fd.Message() != nil:
			for i := range v.List().Len() {
				fieldsSet(v.List().Get(i).Message(), into)
			}
		case fd.IsMap():
		case fd.Message() != nil:
			fieldsSet(v.Message(), into)
		}
		return true
	})
}

// What the client sends is what the hub asked, and nothing else: no principal, no credential, no other connection. The
// bytes are what a plugin receives, read back as the plugin would, and a plugin that is strict about what the host
// sends admits them.
func TestWhatTheClientSendsHoldsOnlyWhatTheHubAsked(t *testing.T) {
	var describe, query [][]byte
	client := clientOf(t, &rogue{
		describe: func(_ context.Context, in *signalspb.DescribeRequest) (*signalspb.Catalog, error) {
			describe = append(describe, marshal(t, in))
			return &signalspb.Catalog{}, nil
		},
		query: func(_ context.Context, in *signalspb.QueryRequest) (*signalspb.QueryResponse, error) {
			query = append(query, marshal(t, in))
			return &signalspb.QueryResponse{}, nil
		},
	})
	_, err := client.Describe(t.Context(), validDescribe())
	require.NoError(t, err)

	rows := validRequest()
	rows.Window = signals.ReadWindow{Rows: &signals.RowsRead{Limit: 50, Cursor: "c", Order: signals.OrderNewestFirst}}
	recipe := validRequest()
	recipe.Recipes = []signals.Recipe{{
		ID: "rate", Evaluator: "beta", Expression: "x", Params: []signals.RecipeParam{{Name: "w", Value: "5m"}},
	}}
	rng := validRequest()
	rng.Window = signals.ReadWindow{Range: &signals.Window{From: testStart, To: testStart + 60_000_000, Step: 15_000_000}}
	for _, r := range []signals.QueryRequest{validRequest(), rows, recipe, rng} {
		_, err = client.Query(t.Context(), r)
		require.NoError(t, err)
	}

	allowed := map[string]bool{}
	for _, name := range []string{
		"DescribeRequest.connection", "QueryRequest.connection", "QueryRequest.subjects", "QueryRequest.signals",
		"QueryRequest.window", "QueryRequest.recipes", "QueryRequest.deadline_ns", "QuerySubject.plugin_id",
		"QuerySubject.subject", "Subject.route", "Subject.reference", "Subject.part", "AccessRoute.connection",
		"ResourceReference.address", "ResourceReference.incarnation", "ResourceAddress.provider",
		"ResourceAddress.authority", "ResourceAddress.type", "ResourceAddress.scope", "ResourceAddress.id",
		"ScopeEntry.dimension", "ScopeEntry.value", "ReadWindow.current", "ReadWindow.range", "ReadWindow.rows",
		"CurrentRead.at", "CurrentRead.max_sample_age_ns", "Window.from", "Window.to", "Window.step", "RowsRead.since",
		"RowsRead.until", "RowsRead.limit", "RowsRead.cursor", "RowsRead.order", "Recipe.id", "Recipe.evaluator",
		"Recipe.expression", "Recipe.params", "RecipeParam.name", "RecipeParam.value",
	} {
		allowed[name] = true
	}
	sent := map[string]bool{}
	for _, data := range describe {
		require.NoError(t, signals.AdmitWire("omniview.sdk.signals.v1.DescribeRequest", data), "a strict plugin admits it")
		message := &signalspb.DescribeRequest{}
		require.NoError(t, proto.Unmarshal(data, message))
		fieldsSet(message.ProtoReflect(), sent)
	}
	for _, data := range query {
		require.NoError(t, signals.AdmitWire("omniview.sdk.signals.v1.QueryRequest", data), "a strict plugin admits it")
		message := &signalspb.QueryRequest{}
		require.NoError(t, proto.Unmarshal(data, message))
		fieldsSet(message.ProtoReflect(), sent)
	}
	require.NotEmpty(t, sent)
	for name := range sent {
		require.True(t, allowed[name], "the client sent %s, which the hub did not ask", name)
	}
}
