package signalsplugin

import (
	"context"

	"google.golang.org/grpc/codes"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// The calls that the host makes inside a session: an update of its selection, a page of its sources and a page of the
// values of one of its facets. Each is decoded and checked before the provider hears of it, answered with the code of
// the kind of the provider's error and no text of it, and its answer is checked before it is sent.

// callFn runs a call on the session of the provider, and builds the answer that is sent.
type callFn func(context.Context, signals.Session) *signalspb.OpenOutput

// callIn is a call of the host, as far as the transport reads it: which session, the number that pairs the answer with
// it, and its kind.
type callIn struct {
	session, number uint64
	kind            callKind
}

// The kinds of call that the host makes inside a session.
type callKind int

const (
	callUpdate callKind = iota
	callList
	callFacets
)

// failure is the failure that a refused session or call is answered with: a gRPC code and no text.
func failure(code codes.Code) *signalspb.Failure {
	return &signalspb.Failure{Code: int32(code)} //nolint:gosec // A gRPC code is at most 16.
}

// callFailure is the answer to a call that failed.
func callFailure(call callIn, f *signalspb.Failure) *signalspb.OpenOutput {
	out := &signalspb.OpenOutput{Session: call.session}
	switch call.kind {
	case callUpdate:
		out.Output = &signalspb.OpenOutput_Update{Update: &signalspb.UpdateOutput{
			Call: call.number, Result: &signalspb.UpdateOutput_Failed{Failed: f},
		}}
	case callList:
		out.Output = &signalspb.OpenOutput_ListSources{ListSources: &signalspb.ListSourcesOutput{
			Call: call.number, Result: &signalspb.ListSourcesOutput_Failed{Failed: f},
		}}
	case callFacets:
		out.Output = &signalspb.OpenOutput_ListFacetValues{ListFacetValues: &signalspb.ListFacetValuesOutput{
			Call: call.number, Result: &signalspb.ListFacetValuesOutput_Failed{Failed: f},
		}}
	}
	return out
}

// callSpec says how one kind of call is served: how its request is decoded and checked, what the provider is asked,
// how its result is checked, and the answer that a result makes.
type callSpec[M, In, Out any] struct {
	decode   func(M) (In, error)
	checkIn  func(In) error
	run      func(context.Context, signals.Session, In) (Out, error)
	checkOut func(Out) error
	wrap     func(callIn, Out) *signalspb.OpenOutput
}

// serveCall hands a call to the session, or answers it with a failure. s is nil for a session that has ended, which
// answers every call with one; a request that does not decode or pass its checks is answered with one before the
// provider hears of it. A call that is numbered zero breaks the protocol.
func serveCall[M, In, Out any](m *serverMux, s *serverSession, call callIn, msg M, spec callSpec[M, In, Out]) error {
	request, err := spec.decode(msg)
	if err == nil {
		err = spec.checkIn(request)
	}
	switch {
	case call.number == 0:
		return violation(sentenceHost)
	case s == nil:
		m.emit(callFailure(call, failure(codes.NotFound)))
	case err != nil:
		m.emit(callFailure(call, failure(codes.InvalidArgument)))
	default:
		s.call(call, func(ctx context.Context, session signals.Session) *signalspb.OpenOutput {
			result, failed := spec.run(ctx, session, request)
			if failed == nil {
				failed = spec.checkOut(result)
			}
			if failed != nil {
				return callFailure(call, failureOf(failed))
			}
			return spec.wrap(call, result)
		})
	}
	return nil
}

//nolint:dupl // The three calls are declared alike, and differ by their types.
func (m *serverMux) update(s *serverSession, id uint64, c *signalspb.UpdateInput) error {
	return serveCall(m, s, callIn{session: id, number: c.GetCall(), kind: callUpdate}, c.GetSelection(),
		callSpec[*signalspb.Selection, signals.Selection, signals.SelectionResult]{
			decode:  signals.SelectionFromProto,
			checkIn: signals.Selection.Validate,
			run: func(ctx context.Context, session signals.Session, in signals.Selection) (signals.SelectionResult, error) {
				return session.Update(ctx, in)
			},
			checkOut: signals.SelectionResult.Validate,
			wrap: func(call callIn, r signals.SelectionResult) *signalspb.OpenOutput {
				return &signalspb.OpenOutput{Session: call.session, Output: &signalspb.OpenOutput_Update{
					Update: &signalspb.UpdateOutput{
						Call: call.number, Result: &signalspb.UpdateOutput_Applied{Applied: r.ToProto()},
					},
				}}
			},
		})
}

//nolint:dupl // The three calls are declared alike, and differ by their types.
func (m *serverMux) listSources(s *serverSession, id uint64, c *signalspb.ListSourcesInput) error {
	return serveCall(m, s, callIn{session: id, number: c.GetCall(), kind: callList}, c.GetRequest(),
		callSpec[*signalspb.SourcesRequest, signals.SourcesRequest, signals.SourcePage]{
			decode:  signals.SourcesRequestFromProto,
			checkIn: signals.SourcesRequest.Validate,
			run: func(ctx context.Context, session signals.Session, in signals.SourcesRequest) (signals.SourcePage, error) {
				return session.ListSources(ctx, in)
			},
			checkOut: signals.SourcePage.Validate,
			wrap: func(call callIn, p signals.SourcePage) *signalspb.OpenOutput {
				return &signalspb.OpenOutput{Session: call.session, Output: &signalspb.OpenOutput_ListSources{
					ListSources: &signalspb.ListSourcesOutput{
						Call: call.number, Result: &signalspb.ListSourcesOutput_Page{Page: p.ToProto()},
					},
				}}
			},
		})
}

//nolint:dupl // The three calls are declared alike, and differ by their types.
func (m *serverMux) listFacetValues(s *serverSession, id uint64, c *signalspb.ListFacetValuesInput) error {
	return serveCall(m, s, callIn{session: id, number: c.GetCall(), kind: callFacets}, c.GetRequest(),
		callSpec[*signalspb.FacetValuesRequest, signals.FacetValuesRequest, signals.FacetValuePage]{
			decode:  signals.FacetValuesRequestFromProto,
			checkIn: signals.FacetValuesRequest.Validate,
			run: func(
				ctx context.Context, session signals.Session, in signals.FacetValuesRequest,
			) (signals.FacetValuePage, error) {
				return session.ListFacetValues(ctx, in)
			},
			checkOut: signals.FacetValuePage.Validate,
			wrap: func(call callIn, p signals.FacetValuePage) *signalspb.OpenOutput {
				return &signalspb.OpenOutput{Session: call.session, Output: &signalspb.OpenOutput_ListFacetValues{
					ListFacetValues: &signalspb.ListFacetValuesOutput{
						Call: call.number, Result: &signalspb.ListFacetValuesOutput_Page{Page: p.ToProto()},
					},
				}}
			},
		})
}
