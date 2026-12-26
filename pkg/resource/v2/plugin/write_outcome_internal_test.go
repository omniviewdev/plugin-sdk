package plugin

import (
	"context"
	"errors"
	"io"
	"strings"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"

	"github.com/omniviewdev/plugin-sdk/internal/actionoutcome"
	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// writtenPlugin serves one type whose Mutate, after it counted the write, answers what answer says.
func writtenPlugin(
	t *testing.T, writes *int, answer func(resourcev2.MutationRequest) (resourcev2.Record, error),
) *resourcev2.Controller[string] {
	t.Helper()
	controller, err := resourcev2.NewController(resourcev2.Config[string]{
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			return dryRunCatalog(updateCapability(true)), nil
		},
		Registrations: []resourcev2.Registration[string]{{
			Type: "opaque/type",
			Mutate: func(_ context.Context, _ *string, request resourcev2.MutationRequest) (resourcev2.Record, error) {
				*writes++
				return answer(request)
			},
			MutateDryRun: func(_ context.Context, _ *string, request resourcev2.MutationRequest) (resourcev2.Record, error) {
				return answer(request)
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close() })
	return controller
}

// tooLarge is a record that no reply may hold.
func tooLarge(resourcev2.MutationRequest) (resourcev2.Record, error) {
	record := storedRecord(false)
	record.Body.Map["blob"] = resourcev2.Value{Kind: "string", String: strings.Repeat("a", MaxWireBytes)}
	return record, nil
}

// ofAnother is a record of another object than the one that was written.
func ofAnother(resourcev2.MutationRequest) (resourcev2.Record, error) {
	record := storedRecord(false)
	record.Reference.Address.ID = "another"
	return record, nil
}

func rateLimited(resourcev2.MutationRequest) (resourcev2.Record, error) {
	return resourcev2.Record{}, resourcev2.NewError("RESOURCE_LIMIT", "too many requests")
}

// An error that follows the provider's write does not say how the write ended. One that is the provider's own answer
// is left as it is: a refusal stays a refusal.
func TestAnErrorAfterTheWriteSaysThatTheOutcomeIsUnknown(t *testing.T) {
	for name, tt := range map[string]struct {
		answer  func(resourcev2.MutationRequest) (resourcev2.Record, error)
		code    string
		unknown bool
	}{
		"a reply that is too large":  {answer: tooLarge, code: "RESOURCE_LIMIT", unknown: true},
		"a reply of another object":  {answer: ofAnother, code: "", unknown: true},
		"the provider's own refusal": {answer: rateLimited, code: "RESOURCE_LIMIT", unknown: false},
	} {
		t.Run(name, func(t *testing.T) {
			writes := 0
			client := NewClient(pipe(t, serverOf(writtenPlugin(t, &writes, tt.answer))))
			ctx := acceptedCatalogContext(context.Background(), t, client, testGet().Route)

			_, err := client.Mutate(ctx, dryRunRequest(false))
			if err == nil || writes != 1 {
				t.Fatalf("err = %v after %d writes, want an error after one", err, writes)
			}
			if tt.code != "" && resourcev2.ErrorCode(err) != tt.code {
				t.Errorf("code = %q, want %q", resourcev2.ErrorCode(err), tt.code)
			}
			if actionoutcome.IsUnknown(err) != tt.unknown {
				t.Errorf("unknown = %v, want %v: %v", actionoutcome.IsUnknown(err), tt.unknown, err)
			}
			// A dry run writes nothing: its errors say nothing of an outcome.
			if _, err = client.MutateDryRun(ctx, dryRunRequest(true)); actionoutcome.IsUnknown(err) {
				t.Errorf("a dry run's error is marked: %v", err)
			}
		})
	}
}

// bareMutator writes and answers for itself, with no controller between it and the transport.
type bareMutator struct {
	*resourcev2.Controller[string]
}

func (bareMutator) Mutate(_ context.Context, request resourcev2.MutationRequest) (resourcev2.Record, error) {
	return ofAnother(request)
}

// The transport checks the record of a plugin that has no controller of the SDK's as well.
func TestARecordTheTransportRefusesAfterTheWriteIsUnknown(t *testing.T) {
	writes := 0
	client := NewClient(pipe(t, serverOf(bareMutator{Controller: writtenPlugin(t, &writes, ofAnother)})))
	ctx := acceptedCatalogContext(context.Background(), t, client, testGet().Route)

	if _, err := client.Mutate(ctx, dryRunRequest(false)); err == nil || !actionoutcome.IsUnknown(err) {
		t.Errorf("err = %v, want a marked one", err)
	}
}

// failingTransport answers a write as the transport does when it cannot carry the reply: with no classification.
type failingTransport struct {
	resourcepb.ResourceProviderServer
}

func (f failingTransport) Call(ctx context.Context, in *resourcepb.Request) (*resourcepb.Response, error) {
	if in.GetMutate() != nil {
		return nil, status.Error(codes.ResourceExhausted, "grpc: trying to send message larger than max")
	}
	return f.ResourceProviderServer.Call(ctx, in)
}

func TestAWriteThatTheTransportFailedHasAnUnknownOutcome(t *testing.T) {
	writes := 0
	s := grpc.NewServer()
	served := &server{impl: writtenPlugin(t, &writes, ofAnother)}
	resourcepb.RegisterResourceProviderServer(s, failingTransport{ResourceProviderServer: served})
	client := NewClient(pipe(t, s))
	ctx := acceptedCatalogContext(context.Background(), t, client, testGet().Route)

	_, err := client.Mutate(ctx, dryRunRequest(false))
	if status.Code(err) != codes.ResourceExhausted || !actionoutcome.IsUnknown(err) {
		t.Errorf("err = %v, unknown = %v, want a marked transport failure", err, actionoutcome.IsUnknown(err))
	}
}

func panics(resourcev2.MutationRequest) (resourcev2.Record, error) { panic("boom") }

// Only a proven refusal stays without the mark of an unknown outcome among what says nothing of how a write ended.
func TestWhatDoesNotSayHowAWriteEndedIsUnknown(t *testing.T) {
	failed := func(err error) func(resourcev2.MutationRequest) (resourcev2.Record, error) {
		return func(resourcev2.MutationRequest) (resourcev2.Record, error) { return resourcev2.Record{}, err }
	}
	for name, tt := range map[string]struct {
		answer           func(resourcev2.MutationRequest) (resourcev2.Record, error)
		unknown, refused bool
	}{
		"a panic after the write": {answer: panics, unknown: true},
		"its own deadline":        {answer: failed(context.DeadlineExceeded), unknown: true},
		"its own cancellation":    {answer: failed(context.Canceled), unknown: true},
		"a lost connection":       {answer: failed(io.ErrUnexpectedEOF), unknown: true},
		"a backend that is away":  {answer: failed(resourcev2.NewError("UNAVAILABLE", "away")), unknown: true},
		"a refusal it names":      {answer: failed(resourcev2.NewError("FORBIDDEN", "no"))},
		"a proven refusal": {
			answer: failed(resourcev2.WriteRefused(resourcev2.NewError("FORBIDDEN", "no"))), refused: true,
		},
		"a proven one of another class": {
			answer: failed(resourcev2.WriteRefused(resourcev2.NewError("UNAVAILABLE", "not sent"))), refused: true,
		},
		"a proven plain error": {answer: failed(resourcev2.WriteRefused(errors.New("not sent"))), refused: true},
	} {
		for transport, serve := range map[string]func(*testing.T, *int) resourcev2.Provider{
			"a controller": func(t *testing.T, writes *int) resourcev2.Provider { return writtenPlugin(t, writes, tt.answer) },
			"a provider of its own": func(t *testing.T, writes *int) resourcev2.Provider {
				return ownMutator{Controller: writtenPlugin(t, writes, ofAnother), answer: tt.answer}
			},
		} {
			// A provider with no controller guards its own panics.
			if transport == "a provider of its own" && name == "a panic after the write" {
				continue
			}
			t.Run(transport+"/"+name, func(t *testing.T) {
				writes := 0
				client := NewClient(pipe(t, serverOf(serve(t, &writes))))
				ctx := acceptedCatalogContext(context.Background(), t, client, testGet().Route)

				_, err := client.Mutate(ctx, dryRunRequest(false))
				if err == nil {
					t.Fatal("no error")
				}
				if actionoutcome.IsUnknown(err) != tt.unknown || resourcev2.IsWriteRefused(err) != tt.refused {
					t.Errorf("unknown = %v, refused = %v, want %v and %v: %v",
						actionoutcome.IsUnknown(err), resourcev2.IsWriteRefused(err), tt.unknown, tt.refused, err)
				}
			})
		}
	}
}

type ownMutator struct {
	*resourcev2.Controller[string]
	answer func(resourcev2.MutationRequest) (resourcev2.Record, error)
}

func (p ownMutator) Mutate(_ context.Context, request resourcev2.MutationRequest) (resourcev2.Record, error) {
	return p.answer(request)
}

// What is refused before the handler is asked is proven: nothing was written.
func TestWhatTheSDKRefusesBeforeTheWriteIsProven(t *testing.T) {
	writes := 0
	controller := writtenPlugin(t, &writes, ofAnother)
	client := NewClient(pipe(t, serverOf(controller)))
	ctx := acceptedCatalogContext(context.Background(), t, client, testGet().Route)

	_, inProcess := controller.Mutate(context.Background(), resourcev2.MutationRequest{})
	_, byTheClient := client.Mutate(ctx, dryRunRequest(true))
	asked := &server{impl: controller}
	_, mutation := asked.Call(announcing(thisSDKAnnounces), &resourcepb.Request{
		Version: contract.ResourceWire, Operation: &resourcepb.Request_Mutate{Mutate: &resourcepb.MutationInput{}},
	})
	_, action := asked.Call(announcing(thisSDKAnnounces), &resourcepb.Request{
		Version: contract.ResourceWire, Operation: &resourcepb.Request_Action{Action: &resourcepb.ActionInput{}},
	})
	for name, err := range map[string]error{
		"the controller": inProcess, "the client": byTheClient,
		"the server, of a mutation": domainError(mutation), "the server, of an action": domainError(action),
	} {
		if err == nil || !resourcev2.IsWriteRefused(err) || actionoutcome.IsUnknown(err) {
			t.Errorf("%s: %v, refused = %v", name, err, resourcev2.IsWriteRefused(err))
		}
	}
	if writes != 0 {
		t.Errorf("%d writes", writes)
	}
}

// movingCatalog is a provider of its own whose catalog changes while it writes.
type movingCatalog struct {
	*resourcev2.Controller[string]
	revision *string
	answer   func(resourcev2.MutationRequest) (resourcev2.Record, error)
}

func (p movingCatalog) Catalog(ctx context.Context, in resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	catalog, err := p.Controller.Catalog(ctx, in)
	if *p.revision != "" {
		catalog.Revision = *p.revision
	}
	return catalog, err
}

func (p movingCatalog) Mutate(_ context.Context, request resourcev2.MutationRequest) (resourcev2.Record, error) {
	*p.revision = "moved"
	return p.answer(request)
}

// A catalog that moves during a write says nothing against what the handler answered.
func TestACatalogThatMovesDuringAWriteKeepsItsAnswer(t *testing.T) {
	for name, tt := range map[string]struct {
		answer  func(resourcev2.MutationRequest) (resourcev2.Record, error)
		code    string
		unknown bool
	}{
		"a refusal": {
			answer: func(resourcev2.MutationRequest) (resourcev2.Record, error) {
				return resourcev2.Record{}, resourcev2.NewError("FORBIDDEN", "no")
			},
			code: "FORBIDDEN",
		},
		"a written record": {
			answer: func(resourcev2.MutationRequest) (resourcev2.Record, error) { return storedRecord(false), nil },
		},
		"an unknown outcome": {
			answer: func(resourcev2.MutationRequest) (resourcev2.Record, error) {
				return resourcev2.Record{}, actionoutcome.MarkUnknown(resourcev2.NewError("UNAVAILABLE", "lost"))
			},
			code: "UNAVAILABLE", unknown: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			writes, revision := 0, ""
			provider := movingCatalog{Controller: writtenPlugin(t, &writes, ofAnother), revision: &revision, answer: tt.answer}
			client := NewClient(pipe(t, serverOf(provider)))
			ctx := acceptedCatalogContext(context.Background(), t, client, testGet().Route)

			_, err := client.Mutate(ctx, dryRunRequest(false))
			if resourcev2.ErrorCode(err) != tt.code || actionoutcome.IsUnknown(err) != tt.unknown {
				t.Errorf("err = %v, unknown = %v", err, actionoutcome.IsUnknown(err))
			}
		})
	}
}

// The SDK's own controller behind its server and client: none of them checks an answered write or action against the
// catalog.
func TestAnAnsweredWriteReachesTheClientWhenTheCatalogMoves(t *testing.T) {
	revision := ""
	moves := func() { revision = "moved" }
	controller, err := resourcev2.NewController(resourcev2.Config[string]{
		Catalog: func(context.Context, resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
			action := resourcev2.Capability{Operation: resourcev2.OperationAction, Scope: resourcev2.QueryScope{}}
			catalog := dryRunCatalog(updateCapability(false), action)
			catalog.Revision += revision
			return catalog, nil
		},
		Registrations: []resourcev2.Registration[string]{{
			Type: "opaque/type",
			Mutate: func(context.Context, *string, resourcev2.MutationRequest) (resourcev2.Record, error) {
				moves()
				return storedRecord(false), nil
			},
			Actions: []sdkaction.Descriptor{{ID: "restart", Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite}},
			Action: func(context.Context, *string, resourcev2.ActionRequest) (resourcev2.Value, error) {
				moves()
				return resourcev2.Value{Kind: "null"}, nil
			},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = controller.Close() })
	client := NewClient(pipe(t, serverOf(controller)))
	for name, write := range map[string]func(context.Context) error{
		"update": func(ctx context.Context) error {
			_, answered := client.Mutate(ctx, dryRunRequest(false))
			return answered
		},
		"action": func(ctx context.Context) error {
			_, answered := client.Action(ctx, resourcev2.ActionRequest{
				Route: testGet().Route, Reference: testGet().Reference, Action: "restart",
				Input: resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}},
			})
			return answered
		},
	} {
		t.Run(name, func(t *testing.T) {
			revision = ""
			answered := write(acceptedCatalogContext(context.Background(), t, client, testGet().Route))
			if answered != nil {
				t.Errorf("err = %v, unknown = %v", answered, actionoutcome.IsUnknown(answered))
			}
			if revision == "" {
				t.Error("the handler did not run")
			}
		})
	}
}

func TestATooLargeRecordOfAProviderOfItsOwnIsUnknown(t *testing.T) {
	writes := 0
	provider := ownMutator{Controller: writtenPlugin(t, &writes, ofAnother), answer: tooLarge}
	client := NewClient(pipe(t, serverOf(provider)))
	ctx := acceptedCatalogContext(context.Background(), t, client, testGet().Route)

	if _, err := client.Mutate(ctx, dryRunRequest(false)); err == nil || !actionoutcome.IsUnknown(err) {
		t.Errorf("err = %v, want a marked one", err)
	}
}

// garbledReply answers a mutation with what the client cannot read.
type garbledReply struct {
	resourcepb.ResourceProviderServer
	garble func(*resourcepb.Response)
}

func (g garbledReply) Call(ctx context.Context, in *resourcepb.Request) (*resourcepb.Response, error) {
	out, err := g.ResourceProviderServer.Call(ctx, in)
	if err == nil && in.GetMutate() != nil {
		g.garble(out)
	}
	return out, err
}

func TestAReplyTheClientCannotReadIsUnknown(t *testing.T) {
	for name, garble := range map[string]func(*resourcepb.Response){
		"of another wire": func(out *resourcepb.Response) { out.Version++ },
		"of another kind": func(out *resourcepb.Response) {
			out.Result = &resourcepb.Response_Features{Features: &resourcepb.FeatureSet{}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			writes := 0
			s := grpc.NewServer()
			served := &server{impl: ownMutator{
				Controller: writtenPlugin(t, &writes, ofAnother),
				answer:     func(resourcev2.MutationRequest) (resourcev2.Record, error) { return storedRecord(false), nil },
			}}
			resourcepb.RegisterResourceProviderServer(s, garbledReply{ResourceProviderServer: served, garble: garble})
			client := NewClient(pipe(t, s))
			ctx := acceptedCatalogContext(context.Background(), t, client, testGet().Route)

			if _, err := client.Mutate(ctx, dryRunRequest(false)); err == nil || !actionoutcome.IsUnknown(err) {
				t.Errorf("err = %v, want a marked one", err)
			}
		})
	}
}

// An action says the same of how it ended as a mutation does.
func TestAnActionSaysWhetherItMayHaveWritten(t *testing.T) {
	for name, tt := range map[string]struct {
		answer           error
		unknown, refused bool
	}{
		"its own deadline":   {answer: context.DeadlineExceeded, unknown: true},
		"a lost connection":  {answer: io.ErrUnexpectedEOF, unknown: true},
		"a refusal it names": {answer: resourcev2.NewError("CONFLICT", "no")},
		"a proven refusal":   {answer: resourcev2.WriteRefused(resourcev2.NewError("CONFLICT", "no")), refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			c := scriptedPair(t, &scriptedActions{
				descriptors: []sdkaction.Descriptor{scriptedFinite()},
				finite: func(context.Context, resourcev2.ActionRequest) (resourcev2.Value, error) {
					return resourcev2.Value{}, tt.answer
				},
			})
			err := awaitEvent(t, runFinite(t, c, scriptedRequest("finite", "")), "the action's result")
			if actionoutcome.IsUnknown(err) != tt.unknown || resourcev2.IsWriteRefused(err) != tt.refused {
				t.Errorf("unknown = %v, refused = %v: %v", actionoutcome.IsUnknown(err), resourcev2.IsWriteRefused(err), err)
			}
		})
	}
}

func TestAnActionCancelledWhileItRunsIsUnknown(t *testing.T) {
	started := make(chan struct{}, 1)
	c := scriptedPair(t, &scriptedActions{
		descriptors: []sdkaction.Descriptor{scriptedFinite()},
		finite: func(ctx context.Context, _ resourcev2.ActionRequest) (resourcev2.Value, error) {
			started <- struct{}{}
			<-ctx.Done()
			return resourcev2.Value{}, ctx.Err()
		},
	})
	result := runFinite(t, c, scriptedRequest("finite", "op-finite"))
	awaitEvent(t, started, "the action starting")
	if found, err := c.CancelAction(t.Context(), "op-finite"); err != nil || !found {
		t.Fatalf("CancelAction found=%v, err=%v", found, err)
	}
	err := awaitEvent(t, result, "the action's result")
	if resourcev2.ErrorCode(err) != "CANCELLED" || !actionoutcome.IsUnknown(err) {
		t.Errorf("err = %v, unknown = %v", err, actionoutcome.IsUnknown(err))
	}
}

// A stream that fails before readiness answers as a call does; one that is lost after it does not say how it ended.
func TestAStreamedActionSaysWhetherItMayHaveWritten(t *testing.T) {
	ready := func(ctx context.Context, out chan<- preparedTestEvent) error { return emit(ctx, out, readyEvent()) }
	for name, tt := range map[string]struct {
		stream           func(context.Context, resourcev2.ActionRequest, chan<- preparedTestEvent) error
		during           func(cancel context.CancelFunc, server *grpc.Server)
		unknown, refused bool
	}{
		"a lost connection before readiness": {
			stream: func(context.Context, resourcev2.ActionRequest, chan<- preparedTestEvent) error {
				return io.ErrUnexpectedEOF
			},
			unknown: true,
		},
		"a proven refusal before readiness": {
			stream: func(context.Context, resourcev2.ActionRequest, chan<- preparedTestEvent) error {
				return resourcev2.WriteRefused(resourcev2.NewError("FORBIDDEN", "no"))
			},
			refused: true,
		},
		"the caller gone after readiness": {
			stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- preparedTestEvent) error {
				if err := ready(ctx, out); err != nil {
					return err
				}
				<-ctx.Done()
				return ctx.Err()
			},
			during:  func(cancel context.CancelFunc, _ *grpc.Server) { cancel() },
			unknown: true,
		},
		"the plugin gone after readiness": {
			stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- preparedTestEvent) error {
				if err := ready(ctx, out); err != nil {
					return err
				}
				<-ctx.Done()
				return ctx.Err()
			},
			during:  func(_ context.CancelFunc, server *grpc.Server) { go server.Stop() },
			unknown: true,
		},
	} {
		t.Run(name, func(t *testing.T) {
			served := serverOf(&scriptedActions{descriptors: []sdkaction.Descriptor{scriptedStreaming()}, stream: tt.stream})
			c := NewClient(pipe(t, served))
			ctx, cancel := context.WithCancel(acceptedCatalogContext(t.Context(), t, c, testGet().Route))
			defer cancel()
			events := make(chan preparedTestEvent)
			result := make(chan error, 1)
			go func() { result <- c.StreamAction(ctx, scriptedRequest("stream", ""), events) }()
			if tt.during != nil {
				awaitEvent(t, events, "readiness")
				tt.during(cancel, served)
			}
			err := awaitEvent(t, result, "the stream ending")
			if err == nil || actionoutcome.IsUnknown(err) != tt.unknown || resourcev2.IsWriteRefused(err) != tt.refused {
				t.Errorf("unknown = %v, refused = %v: %v", actionoutcome.IsUnknown(err), resourcev2.IsWriteRefused(err), err)
			}
		})
	}
}

// A stream that fails after readiness ends as a call would: unknown unless its answer says that nothing was written.
func TestAStreamThatFailsAfterReadinessEndsAsACallWould(t *testing.T) {
	for name, tt := range map[string]struct {
		answer error
		want   sdkaction.EventType
	}{
		"its own deadline":       {answer: context.DeadlineExceeded, want: sdkaction.EventUnknown},
		"a lost connection":      {answer: io.ErrUnexpectedEOF, want: sdkaction.EventUnknown},
		"a backend that is away": {answer: resourcev2.NewError("UNAVAILABLE", "away"), want: sdkaction.EventUnknown},
		"a refusal it names":     {answer: resourcev2.NewError("FORBIDDEN", "no"), want: sdkaction.EventError},
	} {
		t.Run(name, func(t *testing.T) {
			c := scriptedPair(t, &scriptedActions{
				descriptors: []sdkaction.Descriptor{scriptedStreaming()},
				stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- preparedTestEvent) error {
					if err := emit(ctx, out, readyEvent()); err != nil {
						return err
					}
					return tt.answer
				},
			})
			events, err := runStream(t, c, scriptedRequest("stream", ""))
			if err != nil || len(events) != 2 || events[1].Type != tt.want {
				t.Fatalf("events %+v, err %v, want %v", events, err, tt.want)
			}
		})
	}
}

func TestAnUnknownMarkTakesAProofAway(t *testing.T) {
	proven := resourcev2.WriteRefused(resourcev2.NewError("FORBIDDEN", "no"))
	if !resourcev2.IsWriteRefused(proven) || resourcev2.IsWriteRefused(actionoutcome.MarkUnknown(proven)) {
		t.Error("a proof beside an unknown mark was read")
	}
}

func TestAnActionKeepsItsProofWhenItIsCancelled(t *testing.T) {
	started := make(chan struct{}, 1)
	c := scriptedPair(t, &scriptedActions{
		descriptors: []sdkaction.Descriptor{scriptedFinite()},
		finite: func(ctx context.Context, _ resourcev2.ActionRequest) (resourcev2.Value, error) {
			started <- struct{}{}
			<-ctx.Done()
			return resourcev2.Value{}, resourcev2.WriteRefused(ctx.Err())
		},
	})
	result := runFinite(t, c, scriptedRequest("finite", "op-busy"))
	awaitEvent(t, started, "the action starting")

	// Another request for the ID in use proves nothing: the run that holds it may be writing.
	busy := awaitEvent(t, runFinite(t, c, scriptedRequest("finite", "op-busy")), "the second request")
	if busy == nil || resourcev2.IsWriteRefused(busy) || actionoutcome.IsUnknown(busy) {
		t.Errorf("a busy ID: %v, refused = %v", busy, resourcev2.IsWriteRefused(busy))
	}

	if found, err := c.CancelAction(t.Context(), "op-busy"); err != nil || !found {
		t.Fatalf("CancelAction found=%v, err=%v", found, err)
	}
	err := awaitEvent(t, result, "the action's result")
	if !resourcev2.IsWriteRefused(err) || resourcev2.ErrorCode(err) != "CANCELLED" {
		t.Errorf("err = %v, refused = %v", err, resourcev2.IsWriteRefused(err))
	}
}

func TestAStreamRefusedByAdmissionSaysThatNothingWasWritten(t *testing.T) {
	c := scriptedPair(t, &scriptedActions{descriptors: []sdkaction.Descriptor{scriptedStreaming()}})

	_, err := rawActionStream(t, c, scriptedRequest("nothing", ""))

	if err == nil || !resourcev2.IsWriteRefused(domainError(err)) {
		t.Errorf("err = %v", err)
	}
}

func TestAStreamRefusedForItsTargetSaysThatNothingWasWritten(t *testing.T) {
	c := scriptedPair(t, &scriptedActions{descriptors: []sdkaction.Descriptor{scriptedStreaming()}})
	request := scriptedRequest("stream", "")
	request.Reference.Address.Type = "no-such-type"

	_, err := rawActionStream(t, c, request)

	if err == nil || !resourcev2.IsWriteRefused(domainError(err)) {
		t.Errorf("err = %v", err)
	}
}

type panickingClassifier struct{ *resourcev2.Controller[string] }

func (panickingClassifier) ClassifyError(error) error { panic("boom") }

// A classifier that panics does not take away what is known of the write.
func TestAPanicOfTheClassifierKeepsWhatIsKnownOfTheWrite(t *testing.T) {
	s := &server{impl: panickingClassifier{}}
	lost := errors.New("the catalog could not be read")

	got := s.classify(actionoutcome.MarkUnknown(lost))
	if resourcev2.ErrorCode(got) != "INTERNAL" || !actionoutcome.IsUnknown(got) {
		t.Errorf("unknown = %v: %v", actionoutcome.IsUnknown(got), got)
	}
	got = s.classify(resourcev2.WriteRefused(lost))
	if resourcev2.ErrorCode(got) != "INTERNAL" || !resourcev2.IsWriteRefused(got) {
		t.Errorf("refused = %v: %v", resourcev2.IsWriteRefused(got), got)
	}
}

// An error event proves that nothing was written where the run ended with a proven refusal: by the SDK's event for what
// the handler returned, or by the handler's own.
func TestAnActionErrorEventCarriesTheProof(t *testing.T) {
	limited := func() error { return resourcev2.NewError("RESOURCE_LIMIT", "slow down") }
	own := func(cause error) preparedTestEvent {
		return preparedTestEvent{
			Type:  sdkaction.EventError,
			Error: &resourcev2.ResourceOperationError{Code: "RESOURCE_LIMIT", Message: "slow down", Err: cause},
		}
	}
	for name, tt := range map[string]struct {
		end    func(context.Context, chan<- preparedTestEvent) error
		proven bool
	}{
		"a returned refusal": {func(context.Context, chan<- preparedTestEvent) error {
			return resourcev2.WriteRefused(limited())
		}, true},
		"a returned limit with no proof": {func(context.Context, chan<- preparedTestEvent) error { return limited() }, false},
		"the handler's own refusal": {func(ctx context.Context, out chan<- preparedTestEvent) error {
			return emit(ctx, out, own(resourcev2.WriteRefused(limited())))
		}, true},
		"the handler's own error with no proof": {func(ctx context.Context, out chan<- preparedTestEvent) error {
			return emit(ctx, out, own(nil))
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := scriptedPair(t, &scriptedActions{
				descriptors: []sdkaction.Descriptor{scriptedStreaming()},
				stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- preparedTestEvent) error {
					if err := emit(ctx, out, readyEvent()); err != nil {
						return err
					}
					return tt.end(ctx, out)
				},
			})

			events, err := runStream(t, c, scriptedRequest("stream", ""))

			if err != nil || len(events) != 2 || events[1].Type != sdkaction.EventError {
				t.Fatalf("events %+v, err %v", events, err)
			}
			if got := resourcev2.IsWriteRefused(events[1].Error); got != tt.proven {
				t.Errorf("proven = %v, want %v", got, tt.proven)
			}
		})
	}
}

// A host that did not announce the field is sent none: its strict reader would refuse the whole event.
func TestAHostThatDoesNotReadTheProofIsNotSentIt(t *testing.T) {
	c := scriptedPair(t, &scriptedActions{
		descriptors: []sdkaction.Descriptor{scriptedStreaming()},
		stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- preparedTestEvent) error {
			if err := emit(ctx, out, readyEvent()); err != nil {
				return err
			}
			return resourcev2.WriteRefused(resourcev2.NewError("FORBIDDEN", "no"))
		},
	})
	request := scriptedRequest("stream", "")
	wire, err := resourcev2.ToProtoActionRequest(request)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(acceptedCatalogContext(t.Context(), t, c, request.Route), scopeWatchGuard)
	defer cancel()
	// Without Client.announced: what a host on an SDK from before the field sends.
	if ctx, err = outgoingSession(ctx); err != nil {
		t.Fatal(err)
	}
	stream, err := c.conn.NewStream(ctx, &resourcepb.ResourceAncillary_ServiceDesc.Streams[1],
		resourcepb.ResourceAncillary_StreamAction_FullMethodName)
	if err != nil {
		t.Fatal(err)
	}
	if err = stream.SendMsg(&resourcepb.ActionStreamRequest{Version: contract.ResourceWire, Action: wire}); err != nil {
		t.Fatal(err)
	}
	if err = stream.CloseSend(); err != nil {
		t.Fatal(err)
	}
	var last *resourcepb.ActionStreamEvent
	for {
		event := &resourcepb.ActionStreamEvent{}
		if err = stream.RecvMsg(&envelope{message: event}); errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		last = event
	}
	if last.GetType() != string(sdkaction.EventError) || last.GetWriteRefused() {
		t.Errorf("last event %v", last)
	}
}

// A run that named a resource it wrote to proves nothing of itself afterwards, whatever it ends with. A frame that
// names none, which closes the evidence, takes no proof away.
func TestARunThatNamedAResourceProvesNothing(t *testing.T) {
	for name, tt := range map[string]struct {
		said   receiptTestEvent
		proven bool
	}{
		"an accepted one":        {affectedEvent(1, "one", sdkaction.DispositionAccepted), false},
		"one that may have been": {affectedEvent(1, "one", sdkaction.DispositionUncertain), false},
		"a watermark alone":      {affectedWatermark(1), true},
	} {
		t.Run(name, func(t *testing.T) {
			c := scriptedPair(t, &scriptedActions{
				descriptors: []sdkaction.Descriptor{scriptedStreaming()},
				stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- preparedTestEvent) error {
					if err := emitAll(ctx, out, readyEvent(), tt.said); err != nil {
						return err
					}
					return resourcev2.WriteRefused(resourcev2.NewError("FORBIDDEN", "no"))
				},
			})

			events, err := runStream(t, c, scriptedRequest("stream", ""))

			if err != nil || len(events) < 2 || events[len(events)-1].Type != sdkaction.EventError {
				t.Fatalf("events %+v, err %v", events, err)
			}
			if got := resourcev2.IsWriteRefused(events[len(events)-1].Error); got != tt.proven {
				t.Errorf("proven = %v, want %v", got, tt.proven)
			}
		})
	}
}

// Only an error event sends the proof: a handler's event of an outcome that nobody knows carries none, whatever its
// error says, and the host reads it.
func TestAnEventThatIsNotAnErrorSendsNoProof(t *testing.T) {
	c := scriptedPair(t, &scriptedActions{
		descriptors: []sdkaction.Descriptor{scriptedStreaming()},
		stream: func(ctx context.Context, _ resourcev2.ActionRequest, out chan<- preparedTestEvent) error {
			return emitAll(ctx, out, readyEvent(), preparedTestEvent{
				Type: sdkaction.EventUnknown,
				Error: &resourcev2.ResourceOperationError{
					Code: "UNAVAILABLE", Message: "gone",
					Err: resourcev2.WriteRefused(resourcev2.NewError("UNAVAILABLE", "gone")),
				},
			})
		},
	})

	events, err := runStream(t, c, scriptedRequest("stream", ""))

	if err != nil || len(events) != 2 || events[1].Type != sdkaction.EventUnknown {
		t.Fatalf("events %+v, err %v", events, err)
	}
	if resourcev2.IsWriteRefused(events[1].Error) {
		t.Error("an unknown event reads as proven")
	}
}

// hostileEvents is the stream of a plugin of another making: it sends these events, whatever the protocol says of them.
type hostileEvents struct {
	grpc.ClientStream
	events []*resourcepb.ActionStreamEvent
}

func (s *hostileEvents) RecvMsg(m any) error {
	e, ok := m.(*envelope)
	if !ok {
		return errors.New("not an envelope")
	}
	into, ok := e.message.(*resourcepb.ActionStreamEvent)
	if !ok || len(s.events) == 0 {
		return io.EOF
	}
	proto.Merge(into, s.events[0])
	s.events = s.events[1:]
	return nil
}

// The receiving side holds the same rule as the sending side: a proof on anything but an error event, or after a named
// resource, ends the run as unknown.
func TestAProofThatCannotStandEndsUnknown(t *testing.T) {
	frame := func(v receiptTestEvent) *resourcepb.ActionStreamEvent {
		payload, err := v.Affected.MarshalJSON()
		if err != nil {
			t.Fatal(err)
		}
		return &resourcepb.ActionStreamEvent{
			Version: contract.ResourceWire, Type: string(sdkaction.EventAffected), AffectedJson: payload,
		}
	}
	ready := &resourcepb.ActionStreamEvent{Version: contract.ResourceWire, Type: string(sdkaction.EventReady)}
	refusal := &resourcepb.ActionStreamEvent{
		Version: contract.ResourceWire, Type: string(sdkaction.EventError), ErrorCode: "FORBIDDEN", WriteRefused: true,
	}
	marked := frame(affectedEvent(1, "one", sdkaction.DispositionAccepted))
	marked.WriteRefused = true
	for name, tt := range map[string]struct {
		events []*resourcepb.ActionStreamEvent
		stands bool
	}{
		"a proof on a named resource": {[]*resourcepb.ActionStreamEvent{ready, marked}, false},
		"a proof after a named resource": {[]*resourcepb.ActionStreamEvent{
			ready, frame(affectedEvent(1, "one", sdkaction.DispositionAccepted)), refusal,
		}, false},
		"a proof after a watermark": {[]*resourcepb.ActionStreamEvent{ready, frame(affectedWatermark(1)), refusal}, true},
	} {
		t.Run(name, func(t *testing.T) {
			stream, sequence, client := &hostileEvents{events: tt.events}, &actionStreamSequence{}, NewClient(nil)
			var err error
			for range tt.events {
				if _, err = client.receiveActionEvent(stream, sequence, actionEventValidators{}); err != nil {
					break
				}
			}
			if (err == nil) != tt.stands {
				t.Fatalf("err = %v, want the proof to stand: %v", err, tt.stands)
			}
			if err != nil && !actionoutcome.IsUnknown(err) {
				t.Errorf("the failure is not marked unknown: %v", err)
			}
		})
	}
}

func TestOnlyAnActionErrorCanProveThatNothingWasWritten(t *testing.T) {
	ready := true
	event := &resourcepb.ActionStreamEvent{Version: contract.ResourceWire, Type: "complete", WriteRefused: true}
	if _, err := decodeActionEvent(event, &ready, false); err == nil {
		t.Error("a proof on a completed action was read")
	}
}
