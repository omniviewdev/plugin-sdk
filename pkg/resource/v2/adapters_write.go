package resourcev2

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"google.golang.org/protobuf/proto"

	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// ReadCreateFacts reads the consent of a create strictly: it is exactly the document that this version writes, so a
// second one, a member twice or in another letter case is refused too. After an error the host does not offer the
// create.
func ReadCreateFacts(consent json.RawMessage) (CreateFacts, error) {
	var f CreateFacts
	d := json.NewDecoder(strings.NewReader(string(consent)))
	d.DisallowUnknownFields()
	if err := d.Decode(&f); err != nil {
		return CreateFacts{}, NewError(errorCodeUnsupported, "This needs a newer Omniview.")
	}
	if missing := f.Unsaid(); missing != "" {
		return CreateFacts{}, NewError(errorCodeUnsupported, "The plugin does not say: "+missing+".")
	}
	var plain bytes.Buffer
	if again, err := json.Marshal(f); err != nil || json.Compact(&plain, consent) != nil ||
		!bytes.Equal(again, plain.Bytes()) {
		return CreateFacts{}, NewError(errorCodeUnsupported, "This needs a newer Omniview.")
	}
	return f, nil
}

// Encode is the JSON part of a report.
func (r RunReport) Encode() ([]byte, error) {
	switch {
	case r.Going != nil:
		if r.Going.State == "" {
			r.Going.State = Running
		}
		return json.Marshal(struct {
			Says string `json:"says"`
			*RunStatus
		}{"going", r.Going})
	case r.End != nil:
		return json.Marshal(struct {
			Says string `json:"says"`
			*RunEnd
		}{"ended", r.End})
	case r.Cannot != nil:
		return json.Marshal(struct {
			Says string `json:"says"`
			*CannotReport
		}{"cannotTell", r.Cannot})
	}
	return nil, errors.New("an empty report")
}

// DecodeReport reads a report member by member, and lists item by item. What cannot be read costs itself. A document
// that does not say which of the three it is, is no report.
func DecodeReport(data []byte) (RunReport, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return RunReport{}, fmt.Errorf("report: %w", err)
	}
	says := ""
	member(m, "says", &says)
	if says == "cannotTell" {
		c := &CannotReport{}
		c.Seen, _ = objects(m["seen"])
		member(m, "final", &c.Final)
		return RunReport{Cannot: c}, nil
	}
	var f RunFacts
	member(m, "reference", &f.Reference)
	member(m, "more", &f.More)
	member(m, "complete", &f.Complete)
	f.Warnings = texts(m["warnings"])
	var lost uint32
	if f.Objects, lost = objects(m["objects"]); lost > 0 {
		f.More, f.Complete = moreBy(f.More, lost), false
	}
	switch says {
	case "going":
		s := RunStatus{RunFacts: f}
		member(m, "state", &s.State)
		member(m, "effect", &s.Effect)
		s.Waits = texts(m["waits"])
		member(m, "againMs", &s.AgainMS)
		s.Effect = knownEffect(s.Effect)
		return RunReport{Going: &s}, nil
	case "ended":
		e := RunEnd{RunFacts: f}
		member(m, "outcome", &e.Outcome)
		member(m, "effect", &e.Effect)
		member(m, "usable", &e.Usable)
		e.Reason = readReason(m["reason"])
		return Finished(e), nil
	}
	return RunReport{}, errors.New("report: it does not say what it is")
}

func toWrites(in []WriteDeclaration) []*resourcepb.WriteDeclaration {
	var out []*resourcepb.WriteDeclaration
	for _, w := range in {
		out = append(out, &resourcepb.WriteDeclaration{Verb: w.Verb, ConsentJson: w.Consent, HintsJson: w.Hints})
	}
	return out
}

func fromWrites(in []*resourcepb.WriteDeclaration) []WriteDeclaration {
	var out []WriteDeclaration
	for _, w := range in {
		out = append(out, WriteDeclaration{Verb: w.GetVerb(), Consent: w.GetConsentJson(), Hints: w.GetHintsJson()})
	}
	return out
}

func ToProtoWriteHead(h WriteHead) (*resourcepb.WriteHead, error) {
	scope, err := ToProtoQueryScope(h.Target.Scope)
	if err != nil {
		return nil, err
	}
	return &resourcepb.WriteHead{
		Route: &resourcepb.AccessRoute{
			Connection: h.Route.Connection,
		}, RunId: h.RunID, Verb: h.Verb, Name: h.Name, Place: h.Place,
		Target: &resourcepb.TypeActionTarget{
			Provider:  h.Target.Provider,
			Authority: h.Target.Authority,
			Type:      h.Target.Type,
			Scope:     scope,
		},
	}, nil
}

func FromProtoWriteHead(p *resourcepb.WriteHead) (WriteHead, error) {
	target := p.GetTarget()
	if target == nil {
		return WriteHead{}, invalid("missing write head")
	}
	h := WriteHead{
		RunID: p.GetRunId(), Verb: p.GetVerb(), Name: p.GetName(), Place: p.GetPlace(),
		Target: TypeActionTarget{
			Provider: target.GetProvider(), Authority: target.GetAuthority(), Type: target.GetType(),
		},
	}
	var err error
	if h.Route, err = FromProtoAccessRoute(p.GetRoute()); err == nil {
		h.Target.Scope, err = FromProtoQueryScope(target.GetScope())
	}
	return h, err
}

func ToProtoRunRef(r RunRef) (*resourcepb.ObserveRunRequest, error) {
	head, err := ToProtoWriteHead(r.WriteHead)
	return &resourcepb.ObserveRunRequest{Head: head, Handle: toHandle(r.Handle)}, err
}

func FromProtoRunRef(p *resourcepb.ObserveRunRequest) (RunRef, error) {
	head, err := FromProtoWriteHead(p.GetHead())
	head.Followed = true
	return RunRef{WriteHead: head, Handle: fromHandle(p.GetHandle())}, err
}

func toHandle(h Handle) *resourcepb.RunHandle {
	if len(h.Data) == 0 {
		return nil
	}
	return &resourcepb.RunHandle{Format: h.Format, Data: h.Data}
}

func fromHandle(p *resourcepb.RunHandle) Handle {
	return Handle{Format: p.GetFormat(), Data: p.GetData()}
}

// ToProtoRunAnswer never loses an end: a record that cannot be sent is left out, and a report is cut to its bound.
func ToProtoRunAnswer(a RunAnswer) (*resourcepb.RunAnswer, error) {
	switch {
	case a.Refused != nil:
		p := &resourcepb.RunRefusal{
			Code:    a.Refused.Code,
			Word:    a.Refused.Word,
			Message: a.Refused.Message,
			Asked:   a.Refused.Asked,
		}
		for path, message := range a.Refused.Fields {
			p.Fields = append(p.Fields, &resourcepb.FieldProblem{Path: path, Message: message})
		}
		return &resourcepb.RunAnswer{Answer: &resourcepb.RunAnswer_Refused{Refused: p}}, nil
	case a.Report != nil:
		r := a.Report.owned() // fit cuts, and the answer is kept for other readers.
		if len(r.Handle.Data) > MaxHandleBytes {
			return nil, limited("The handle is too long.")
		}
		raw, err := r.fit()
		if err != nil {
			return nil, err
		}
		p := &resourcepb.RunReport{ReportJson: raw, Handle: toHandle(r.Handle)}
		if f := r.facts(); f != nil && f.Record != nil {
			if record, bad := ToProtoRecord(*f.Record); bad == nil {
				var failed error
				if p.Record, failed = proto.Marshal(record); failed != nil {
					return nil, failed
				}
			}
		}
		return &resourcepb.RunAnswer{Answer: &resourcepb.RunAnswer_Report{Report: p}}, nil
	}
	return &resourcepb.RunAnswer{Answer: &resourcepb.RunAnswer_Paused{Paused: a.Paused}}, nil
}

// FromProtoRunAnswer reads an answer. record is what it carried of the record, for the caller to admit.
func FromProtoRunAnswer(p *resourcepb.RunAnswer) (RunAnswer, []byte, error) {
	switch v := p.GetAnswer().(type) {
	case *resourcepb.RunAnswer_Refused:
		r := Refusal{
			Reason: Reason{Code: v.Refused.GetCode(), Word: v.Refused.GetWord(), Message: v.Refused.GetMessage()},
			Asked:  v.Refused.GetAsked(),
		}
		for _, f := range v.Refused.GetFields() {
			if r.Fields == nil {
				r.Fields = map[string]string{}
			}
			r.Fields[f.GetPath()] = f.GetMessage()
		}
		return RunAnswer{Refused: &r}, nil, nil
	case *resourcepb.RunAnswer_Report:
		r, err := DecodeReport(v.Report.GetReportJson())
		r.Handle = fromHandle(v.Report.GetHandle())
		return RunAnswer{Report: &r}, v.Report.GetRecord(), err
	case *resourcepb.RunAnswer_Paused:
		if v.Paused != "" {
			return RunAnswer{Paused: v.Paused}, nil, nil
		}
	}
	return RunAnswer{}, nil, invalid("an empty answer")
}

// WithRecord puts a record into a report that carries one.
func (r *RunReport) WithRecord(p *resourcepb.Record) {
	if f := r.facts(); f != nil {
		if record, err := FromProtoRecord(p); err == nil {
			f.Record = &record
		}
	}
}
