package logsv2

import (
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	logsv2pb "github.com/omniviewdev/plugin-sdk/proto/v2/logs"
)

// originBodyField is the field of SourceOrigin that holds the resource's body.
const originBodyField protowire.Number = 3

// ---------------------------------------------------------------------------------------
// enums

// The enums of this package have the numbers of the enums of the proto, so a conversion is the
// number itself. A number that the SDK does not know stays as it came, in either direction, and
// equals none of the constants: it is not read as a value the SDK knows (the contract's rule for
// enums, see logs.proto), and a test pins the numbers of every constant to the proto's.

func sourceStateToProto(s SourceState) logsv2pb.SourceState { return logsv2pb.SourceState(s) }

func sourceStateFromProto(s logsv2pb.SourceState) SourceState { return SourceState(s) }

func waitingReasonToProto(w WaitingReason) logsv2pb.WaitingReason { return logsv2pb.WaitingReason(w) }

func waitingReasonFromProto(w logsv2pb.WaitingReason) WaitingReason { return WaitingReason(w) }

func optionKindToProto(k OptionKind) logsv2pb.LogOptionKind { return logsv2pb.LogOptionKind(k) }

func optionKindFromProto(k logsv2pb.LogOptionKind) OptionKind { return OptionKind(k) }

func sessionStatusToProto(s SessionStatus) logsv2pb.SessionStatus { return logsv2pb.SessionStatus(s) }

func sessionStatusFromProto(s logsv2pb.SessionStatus) SessionStatus { return SessionStatus(s) }

func endCauseToProto(c EndCause) logsv2pb.SessionEndCause { return logsv2pb.SessionEndCause(c) }

func endCauseFromProto(c logsv2pb.SessionEndCause) EndCause { return EndCause(c) }

func lineOriginToProto(o LogLineOrigin) logsv2pb.LogLineOrigin { return logsv2pb.LogLineOrigin(o) }

func lineOriginFromProto(o logsv2pb.LogLineOrigin) LogLineOrigin { return LogLineOrigin(o) }

func levelToProto(l LogLevel) logsv2pb.LogLevel { return logsv2pb.LogLevel(l) }

func levelFromProto(l logsv2pb.LogLevel) LogLevel { return LogLevel(l) }

// ---------------------------------------------------------------------------------------
// sources and selections

func refToProto(r SourceRef) *logsv2pb.SourceRef {
	return &logsv2pb.SourceRef{Origin: r.Origin, Id: r.ID}
}

func refFromProto(p *logsv2pb.SourceRef) SourceRef {
	return SourceRef{Origin: p.GetOrigin(), ID: p.GetId()}
}

func refsToProto(refs []SourceRef) []*logsv2pb.SourceRef {
	if len(refs) == 0 {
		return nil
	}
	out := make([]*logsv2pb.SourceRef, len(refs))
	for i, r := range refs {
		out[i] = refToProto(r)
	}
	return out
}

func refsFromProto(refs []*logsv2pb.SourceRef) []SourceRef {
	if len(refs) == 0 {
		return nil
	}
	out := make([]SourceRef, len(refs))
	for i, r := range refs {
		out[i] = refFromProto(r)
	}
	return out
}

func infoToProto(i SourceInfo) *logsv2pb.SourceInfo {
	return &logsv2pb.SourceInfo{
		Ref: refToProto(i.Ref), Kind: i.Kind, Label: i.Label, Labels: i.Labels, IsDefault: i.Default,
		State: sourceStateToProto(i.State), WaitingReason: waitingReasonToProto(i.WaitingReason),
		FailureCode: i.FailureCode, FailureMessage: i.FailureMessage, EndedMessage: i.EndedMessage,
		Selected: i.Selected, Pinned: i.Pinned,
	}
}

func infoFromProto(p *logsv2pb.SourceInfo) SourceInfo {
	return SourceInfo{
		Ref: refFromProto(p.GetRef()), Kind: p.GetKind(), Label: p.GetLabel(), Labels: p.GetLabels(),
		Default: p.GetIsDefault(), State: sourceStateFromProto(p.GetState()),
		WaitingReason: waitingReasonFromProto(p.GetWaitingReason()), FailureCode: p.GetFailureCode(),
		FailureMessage: p.GetFailureMessage(), EndedMessage: p.GetEndedMessage(),
		Selected: p.GetSelected(), Pinned: p.GetPinned(),
	}
}

func infosToProto(infos []SourceInfo) []*logsv2pb.SourceInfo {
	out := make([]*logsv2pb.SourceInfo, len(infos))
	for i := range infos {
		out[i] = infoToProto(infos[i])
	}
	return out
}

func infosFromProto(infos []*logsv2pb.SourceInfo) []SourceInfo {
	out := make([]SourceInfo, len(infos))
	for i, p := range infos {
		out[i] = infoFromProto(p)
	}
	return out
}

func filtersToProto(where []DimensionFilter) []*logsv2pb.DimensionFilter {
	if len(where) == 0 {
		return nil
	}
	out := make([]*logsv2pb.DimensionFilter, len(where))
	for i, f := range where {
		out[i] = &logsv2pb.DimensionFilter{Key: f.Key, Values: f.Values, Not: f.Not}
	}
	return out
}

func filtersFromProto(where []*logsv2pb.DimensionFilter) []DimensionFilter {
	if len(where) == 0 {
		return nil
	}
	out := make([]DimensionFilter, len(where))
	for i, f := range where {
		out[i] = DimensionFilter{Key: f.GetKey(), Values: f.GetValues(), Not: f.GetNot()}
	}
	return out
}

func selectionToProto(s SourceSelection) *logsv2pb.SourceSelection {
	p := &logsv2pb.SourceSelection{Include: refsToProto(s.Include), Exclude: refsToProto(s.Exclude)}
	for _, r := range s.Rules {
		p.Rules = append(p.Rules, &logsv2pb.SourceRule{DefaultsOnly: r.DefaultsOnly, Text: r.Text, Where: filtersToProto(r.Where)})
	}
	return p
}

func selectionFromProto(p *logsv2pb.SourceSelection) SourceSelection {
	s := SourceSelection{Include: refsFromProto(p.GetInclude()), Exclude: refsFromProto(p.GetExclude())}
	for _, r := range p.GetRules() {
		s.Rules = append(s.Rules, SourceRule{DefaultsOnly: r.GetDefaultsOnly(), Text: r.GetText(), Where: filtersFromProto(r.GetWhere())})
	}
	return s
}

// ---------------------------------------------------------------------------------------
// supported resources

func resourceInfoToProto(r ResourceInfo) *logsv2pb.ResourceInfo {
	p := &logsv2pb.ResourceInfo{Resource: r.Resource, LimitCeiling: r.LimitCeiling}
	for _, d := range r.Dimensions {
		p.Dimensions = append(p.Dimensions, &logsv2pb.SourceDimension{Key: d.Key, Label: d.Label})
	}
	for _, o := range r.Options {
		p.Options = append(p.Options, &logsv2pb.LogOption{Kind: optionKindToProto(o.Kind), Label: o.Label})
	}
	return p
}

func resourceInfoFromProto(p *logsv2pb.ResourceInfo) ResourceInfo {
	r := ResourceInfo{Resource: p.GetResource(), LimitCeiling: p.GetLimitCeiling()}
	for _, d := range p.GetDimensions() {
		r.Dimensions = append(r.Dimensions, SourceDimension{Key: d.GetKey(), Label: d.GetLabel()})
	}
	for _, o := range p.GetOptions() {
		r.Options = append(r.Options, LogOption{Kind: optionKindFromProto(o.GetKind()), Label: o.GetLabel()})
	}
	return r
}

// ---------------------------------------------------------------------------------------
// the session

func sessionOptionsToProto(o LogSessionOptions) *logsv2pb.LogSessionOptions {
	p := &logsv2pb.LogSessionOptions{
		Follow: o.Follow, TailBudget: o.TailBudget, Previous: o.Previous, ReplayMarkers: o.ReplayMarkers,
	}
	if o.SinceTime != nil {
		p.SinceTime = timestamppb.New(*o.SinceTime)
	}
	return p
}

func sessionOptionsFromProto(p *logsv2pb.LogSessionOptions) LogSessionOptions {
	o := LogSessionOptions{
		Follow: p.GetFollow(), TailBudget: p.GetTailBudget(), Previous: p.GetPrevious(), ReplayMarkers: p.GetReplayMarkers(),
	}
	if p.GetSinceTime() != nil {
		since := p.GetSinceTime().AsTime()
		o.SinceTime = &since
	}
	return o
}

// countToProto encodes a count that may be unknown: an unknown count stays absent.
func countToProto(n *int) *uint32 {
	if n == nil {
		return nil
	}
	return new(uint32(max(*n, 0)))
}

// countFromProto decodes a count that may be absent: an absent count is unknown, never zero.
func countFromProto(n *uint32) *int {
	if n == nil {
		return nil
	}
	return new(int(*n))
}

func summaryToProto(s Summary) *logsv2pb.SessionSummary {
	return &logsv2pb.SessionSummary{
		Total: countToProto(s.Total), Selected: countToProto(s.Selected), Streaming: uint32(max(s.Streaming, 0)),
		Waiting: countToProto(s.Waiting), Pending: countToProto(s.Pending), Failed: countToProto(s.Failed),
		FailureClass: s.FailureClass, Limit: s.Limit, Ceiling: s.Ceiling, Revision: s.Revision,
		CatalogStopped: s.CatalogStopped,
	}
}

// summaryFromProto decodes a summary. A summary that is missing is one with no count: a reply of a
// plugin that does not know them.
func summaryFromProto(p *logsv2pb.SessionSummary) Summary {
	if p == nil {
		return Summary{}
	}
	return Summary{
		Total: countFromProto(p.Total), Selected: countFromProto(p.Selected), Streaming: int(p.GetStreaming()),
		Waiting: countFromProto(p.Waiting), Pending: countFromProto(p.Pending), Failed: countFromProto(p.Failed),
		FailureClass: p.GetFailureClass(), Limit: p.GetLimit(), Ceiling: p.GetCeiling(), Revision: p.GetRevision(),
		CatalogStopped: p.GetCatalogStopped(),
	}
}

// sessionToProto encodes a snapshot of a session.
func sessionToProto(s *Session) *logsv2pb.Session {
	p := &logsv2pb.Session{
		Id: s.ID, Options: sessionOptionsToProto(s.Options), Status: sessionStatusToProto(s.Status),
		EndCause: endCauseToProto(s.EndCause), EndMessage: s.EndMessage, Summary: summaryToProto(s.Summary),
		Sources: infosToProto(s.Sources), ReplayMarkers: s.ReplayMarkers, CreatedAt: timestamppb.New(s.CreatedAt),
	}
	for _, o := range s.Origins {
		p.Origins = append(p.Origins, &logsv2pb.OriginInfo{ResourceKey: o.ResourceKey, ResourceId: o.ResourceID})
	}
	return p
}

// sessionFromProto decodes a snapshot of a session.
func sessionFromProto(p *logsv2pb.Session) *Session {
	s := &Session{
		ID: p.GetId(), Options: sessionOptionsFromProto(p.GetOptions()), Status: sessionStatusFromProto(p.GetStatus()),
		EndCause: endCauseFromProto(p.GetEndCause()), EndMessage: p.GetEndMessage(),
		Summary: summaryFromProto(p.GetSummary()), Sources: infosFromProto(p.GetSources()),
		ReplayMarkers: p.GetReplayMarkers(), CreatedAt: p.GetCreatedAt().AsTime(),
	}
	for _, o := range p.GetOrigins() {
		s.Origins = append(s.Origins, OriginInfo{ResourceKey: o.GetResourceKey(), ResourceID: o.GetResourceId()})
	}
	return s
}

// validateSessionResult accepts only a session that carries an ID and a valid time and is
// bounded.
func validateSessionResult(s *Session) error {
	if s == nil || s.ID == "" {
		return resourceError("PROVIDER_ERROR", "Logs response requires a session ID.")
	}
	if err := timestamppb.New(s.CreatedAt).CheckValid(); err != nil {
		return resourceError("PROVIDER_ERROR", "Invalid logs session timestamp.")
	}
	return resourcev2.ValidateMetadata(s)
}

// ---------------------------------------------------------------------------------------
// the create request

// originToProto encodes an origin without its body, and returns the size of the body when it
// is encoded, so that the frame can be bounded before the body is.
func originToProto(o SourceOrigin) (*logsv2pb.SourceOrigin, int, error) {
	p := &logsv2pb.SourceOrigin{ResourceKey: o.ResourceKey, ResourceId: o.ResourceID}
	var err error
	if o.Reference != nil {
		if p.Reference, err = resourcev2.ToProtoResourceReference(*o.Reference); err != nil {
			return nil, 0, err
		}
	}
	if o.Route != nil {
		if p.Route, err = resourcev2.ToProtoAccessRoute(*o.Route); err != nil {
			return nil, 0, err
		}
	}
	body := -1
	if o.ResourceData != nil {
		if body, err = resourcev2.ValueWireSize(*o.ResourceData); err != nil {
			return nil, 0, err
		}
	}
	return p, body, nil
}

// ToProto validates the options and bounds the encoded frame before it allocates the
// resource bodies.
func (o CreateSessionOptions) ToProto() (*logsv2pb.CreateSessionRequest, error) {
	if err := o.Validate(); err != nil {
		return nil, err
	}
	p := &logsv2pb.CreateSessionRequest{
		SessionId: o.SessionID, Selection: selectionToProto(o.Selection), Limit: o.Limit,
		Options: sessionOptionsToProto(o.Options),
	}
	// The bodies are not in p yet. Each adds its own tag and bytes to the origin that holds it,
	// and the origin's length grows with it.
	extra := 0
	for i := range o.Origins {
		origin, body, err := originToProto(o.Origins[i])
		if err != nil {
			return nil, err
		}
		p.Origins = append(p.Origins, origin)
		if body >= 0 {
			plain := proto.Size(origin)
			full := plain + protowire.SizeTag(originBodyField) + protowire.SizeBytes(body)
			extra += protowire.SizeBytes(full) - protowire.SizeBytes(plain)
		}
	}
	if proto.Size(p)+extra > resourcev2.MaxMessageBytes {
		return nil, resourceError("RESOURCE_LIMIT", "Logs frame exceeds wire limit.")
	}
	for i := range o.Origins {
		if o.Origins[i].ResourceData == nil {
			continue
		}
		body, err := resourcev2.ToProtoValue(*o.Origins[i].ResourceData)
		if err != nil {
			return nil, err
		}
		p.Origins[i].ResourceData = body
	}
	return p, nil
}

// CreateSessionOptionsFromProto decodes a create request: it refuses a frame that is too large
// and a field the contract does not have, and validates what it decodes.
func CreateSessionOptionsFromProto(p *logsv2pb.CreateSessionRequest) (CreateSessionOptions, error) {
	var o CreateSessionOptions
	if p == nil {
		return o, resourceError("INVALID_REQUEST", "Request must not be nil.")
	}
	if proto.Size(p) > resourcev2.MaxMessageBytes {
		return o, resourceError("RESOURCE_LIMIT", "Logs frame exceeds wire limit.")
	}
	if len(p.ProtoReflect().GetUnknown()) != 0 {
		return o, resourceError("UNSUPPORTED", "Unknown or retired logs field.")
	}
	if p.GetOptions().GetSinceTime() != nil {
		if err := p.GetOptions().GetSinceTime().CheckValid(); err != nil {
			return o, resourceError("INVALID_REQUEST", "Invalid logs since timestamp.")
		}
	}
	o = CreateSessionOptions{
		SessionID: p.GetSessionId(), Selection: selectionFromProto(p.GetSelection()), Limit: p.GetLimit(),
		Options: sessionOptionsFromProto(p.GetOptions()),
	}
	for _, op := range p.GetOrigins() {
		origin := SourceOrigin{ResourceKey: op.GetResourceKey(), ResourceID: op.GetResourceId()}
		if op.GetReference() != nil {
			ref, err := resourcev2.FromProtoResourceReference(op.GetReference())
			if err != nil {
				return o, err
			}
			origin.Reference = &ref
		}
		if op.GetRoute() != nil {
			route, err := resourcev2.FromProtoAccessRoute(op.GetRoute())
			if err != nil {
				return o, err
			}
			origin.Route = &route
		}
		if err := origin.validate(); err != nil {
			return o, err
		}
		if op.GetResourceData() != nil {
			body, err := resourcev2.FromProtoValue(op.GetResourceData())
			if err != nil {
				return o, err
			}
			origin.ResourceData = &body
		}
		o.Origins = append(o.Origins, origin)
	}
	return o, o.Validate()
}

// ---------------------------------------------------------------------------------------
// the catalog calls

func listSourcesRequestToProto(sessionID string, r ListSourcesRequest) *logsv2pb.ListSourcesRequest {
	p := &logsv2pb.ListSourcesRequest{
		SessionId: sessionID, Text: r.Text, Where: filtersToProto(r.Where), Cursor: r.Cursor,
		Limit: int32(max(min(r.Limit, MaxPageSize), 0)),
	}
	for _, s := range r.States {
		p.States = append(p.States, sourceStateToProto(s))
	}
	return p
}

func listSourcesRequestFromProto(p *logsv2pb.ListSourcesRequest) ListSourcesRequest {
	r := ListSourcesRequest{Text: p.GetText(), Where: filtersFromProto(p.GetWhere()), Cursor: p.GetCursor(), Limit: int(p.GetLimit())}
	for _, s := range p.GetStates() {
		r.States = append(r.States, sourceStateFromProto(s))
	}
	return r
}

func sourcePageToProto(page *SourcePage) *logsv2pb.ListSourcesResponse {
	p := &logsv2pb.ListSourcesResponse{
		Sources: infosToProto(page.Sources), Next: page.Next, Revision: page.Revision,
		Total: countToProto(page.Total), Matching: countToProto(page.Matching),
	}
	for _, f := range page.Facets {
		facet := &logsv2pb.Facet{Key: f.Key, More: f.More}
		for _, v := range f.Values {
			facet.Values = append(facet.Values, &logsv2pb.FacetValue{Value: v.Value, Count: countToProto(v.Count)})
		}
		p.Facets = append(p.Facets, facet)
	}
	return p
}

func sourcePageFromProto(p *logsv2pb.ListSourcesResponse) *SourcePage {
	page := &SourcePage{
		Sources: infosFromProto(p.GetSources()), Next: p.GetNext(), Revision: p.GetRevision(),
		Total: countFromProto(p.Total), Matching: countFromProto(p.Matching),
	}
	for _, f := range p.GetFacets() {
		facet := Facet{Key: f.GetKey(), More: f.GetMore()}
		for _, v := range f.GetValues() {
			facet.Values = append(facet.Values, FacetValue{Value: v.GetValue(), Count: countFromProto(v.Count)})
		}
		page.Facets = append(page.Facets, facet)
	}
	return page
}

func facetValuesRequestToProto(sessionID string, r FacetValuesRequest) *logsv2pb.ListFacetValuesRequest {
	return &logsv2pb.ListFacetValuesRequest{
		SessionId: sessionID, Key: r.Key, Text: r.Text, Cursor: r.Cursor, Limit: int32(max(min(r.Limit, MaxPageSize), 0)),
	}
}

func facetValuesRequestFromProto(p *logsv2pb.ListFacetValuesRequest) FacetValuesRequest {
	return FacetValuesRequest{Key: p.GetKey(), Text: p.GetText(), Cursor: p.GetCursor(), Limit: int(p.GetLimit())}
}

func facetValuesToProto(page *FacetValuePage) *logsv2pb.ListFacetValuesResponse {
	p := &logsv2pb.ListFacetValuesResponse{Next: page.Next}
	for _, v := range page.Values {
		p.Values = append(p.Values, &logsv2pb.FacetValue{Value: v.Value, Count: countToProto(v.Count)})
	}
	return p
}

func facetValuesFromProto(p *logsv2pb.ListFacetValuesResponse) *FacetValuePage {
	page := &FacetValuePage{Next: p.GetNext()}
	for _, v := range p.GetValues() {
		page.Values = append(page.Values, FacetValue{Value: v.GetValue(), Count: countFromProto(v.Count)})
	}
	return page
}

// ---------------------------------------------------------------------------------------
// the stream

func streamInputToProto(in StreamInput) *logsv2pb.StreamInput {
	return &logsv2pb.StreamInput{SessionId: in.SessionID, Command: logsv2pb.StreamCommand(in.Command)}
}

func streamInputFromProto(p *logsv2pb.StreamInput) StreamInput {
	return StreamInput{SessionID: p.GetSessionId(), Command: StreamCommand(p.GetCommand())}
}

// batchToProto encodes a batch. Its lines share one allocation: the generated messages are
// filled where they are, never copied.
func batchToProto(b *LogLineBatch) *logsv2pb.LogLineBatch {
	p := &logsv2pb.LogLineBatch{}
	if len(b.Sources) > 0 {
		p.Sources = make([]*logsv2pb.SourceEntry, len(b.Sources))
		for i := range b.Sources {
			e := &b.Sources[i]
			p.Sources[i] = &logsv2pb.SourceEntry{
				N: e.N, Origin: e.Ref.Origin, Id: e.Ref.ID, Label: e.Label, Labels: e.Labels, Replay: e.Replay,
			}
		}
	}
	backing := make([]logsv2pb.LogLine, len(b.Lines))
	p.Lines = make([]*logsv2pb.LogLine, len(b.Lines))
	for i := range b.Lines {
		l, out := &b.Lines[i], &backing[i]
		out.N, out.TimestampUs, out.Content = l.N, l.TimestampMicros, l.Content
		out.Level, out.Origin, out.Replay = levelToProto(l.Level), lineOriginToProto(l.Origin), l.Replay
		p.Lines[i] = out
	}
	return p
}

func batchFromProto(p *logsv2pb.LogLineBatch) *LogLineBatch {
	b := &LogLineBatch{}
	if n := len(p.GetSources()); n > 0 {
		b.Sources = make([]SourceEntry, n)
		for i, e := range p.GetSources() {
			b.Sources[i] = SourceEntry{
				N: e.GetN(), Ref: SourceRef{Origin: e.GetOrigin(), ID: e.GetId()}, Label: e.GetLabel(),
				Labels: e.GetLabels(), Replay: e.GetReplay(),
			}
		}
	}
	b.Lines = make([]LogLine, len(p.GetLines()))
	for i, l := range p.GetLines() {
		b.Lines[i] = LogLine{
			N: l.GetN(), TimestampMicros: l.GetTimestampUs(), Content: l.GetContent(), Level: levelFromProto(l.GetLevel()),
			Origin: lineOriginFromProto(l.GetOrigin()), Replay: l.GetReplay(),
		}
	}
	return b
}

// streamOutputToProto encodes a message of the stream. An output that carries neither a batch
// nor an event has no payload.
func streamOutputToProto(o *StreamOutput) *logsv2pb.StreamOutput {
	p := &logsv2pb.StreamOutput{SessionId: o.SessionID}
	switch {
	case o.Batch != nil:
		p.Payload = &logsv2pb.StreamOutput_Batch{Batch: batchToProto(o.Batch)}
	case o.Event != nil:
		eventToProto(o.Event, p)
	}
	return p
}

func eventToProto(e *Event, p *logsv2pb.StreamOutput) {
	switch e.Type {
	case EventSourceState:
		p.Payload = &logsv2pb.StreamOutput_SourceState{SourceState: &logsv2pb.SourceStateEvent{Source: infoToProto(e.Source)}}
	case EventSourceCaughtUp:
		p.Payload = &logsv2pb.StreamOutput_CaughtUp{CaughtUp: &logsv2pb.SourceCaughtUpEvent{Ref: refToProto(e.Ref)}}
	case EventSummary:
		p.Payload = &logsv2pb.StreamOutput_Summary{Summary: &logsv2pb.SummaryEvent{Summary: summaryToProto(e.Summary)}}
	case EventSessionReady:
		p.Payload = &logsv2pb.StreamOutput_Ready{Ready: &logsv2pb.SessionReadyEvent{}}
	case EventSessionEnded:
		p.Payload = &logsv2pb.StreamOutput_Ended{Ended: &logsv2pb.SessionEndedEvent{Cause: endCauseToProto(e.Cause), Message: e.Message}}
	}
}

// streamOutputFromProto decodes a message of the stream; a payload this SDK does not know
// is no payload, never another one.
func streamOutputFromProto(p *logsv2pb.StreamOutput) StreamOutput {
	o := StreamOutput{SessionID: p.GetSessionId()}
	switch payload := p.GetPayload().(type) {
	case *logsv2pb.StreamOutput_Batch:
		o.Batch = batchFromProto(payload.Batch)
	case *logsv2pb.StreamOutput_SourceState:
		o.Event = &Event{Type: EventSourceState, Source: infoFromProto(payload.SourceState.GetSource())}
	case *logsv2pb.StreamOutput_CaughtUp:
		o.Event = &Event{Type: EventSourceCaughtUp, Ref: refFromProto(payload.CaughtUp.GetRef())}
	case *logsv2pb.StreamOutput_Summary:
		o.Event = &Event{Type: EventSummary, Summary: summaryFromProto(payload.Summary.GetSummary())}
	case *logsv2pb.StreamOutput_Ready:
		o.Event = &Event{Type: EventSessionReady}
	case *logsv2pb.StreamOutput_Ended:
		o.Event = &Event{
			Type: EventSessionEnded, Cause: endCauseFromProto(payload.Ended.GetCause()), Message: payload.Ended.GetMessage(),
		}
	}
	return o
}
