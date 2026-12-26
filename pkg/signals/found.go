package signals

import (
	"context"
	"time"

	signalspb "github.com/omniviewdev/plugin-sdk/proto/v1/signals"
)

// MaxFoundSources is the most of the sources that were found in one connection that a host shows. It takes out what a
// person hid first: a plugin sends up to MaxFoundSourcesSent. The SDK holds no answer to it.
const MaxFoundSources = 64

// SourceFinder is the optional half of a connection's plugin that says what in the connection looks like a data source:
// a service or an ingress that is named as one, for example. A provider that does not implement it is never asked, and
// the server answers Unimplemented for it, as a plugin built before the call does.
//
// It gives names only, from what the plugin already reads: it contacts nothing that it found, and it holds no secret
// and no text of a server.
type SourceFinder interface {
	// FindSources answers a request that is valid, for a connection that the plugin has started. The plugin's server
	// leaves out a source that breaks a rule and then what is over MaxFoundSourcesSent, and says that more were left
	// out.
	FindSources(ctx context.Context, request FindSourcesRequest) (FoundSources, error)
}

// FindSourcesRequest asks what a connection holds.
type FindSourcesRequest struct {
	Connection string
	// Deadline is how long the provider has, above zero and at most MaxDeadline.
	Deadline time.Duration
}

// FoundSources are the sources that were found in a connection.
type FoundSources struct {
	Sources []FoundSource
	// More says that more were found than are said.
	More bool
	// ReadKinds are the kinds of object that were read for this answer, such as Service and Ingress, as the ObjectKind
	// of a source names them: words of the plugin, at most MaxFoundKinds of at most MaxSettingNameBytes each. A host
	// that was told of a source of a kind that is not among them may go on saying it. None says nothing of what was
	// read, and the answer is then all that is known.
	ReadKinds []string
}

// FoundSource is something in a connection that looks like a data source.
type FoundSource struct {
	// Type is the kind of source that it looks like: the SourceType.ID of the product, such as prometheus.
	Type string
	// Name is what a person reads, at most MaxDisplayBytes, and Where says where in the connection it is, at most
	// MaxFoundWhereBytes.
	Name, Where string
	// Address is the http or https URL that a host could reach it at, with no user, query or fragment, and empty when
	// the plugin knows none, as for a service that only the inside of a cluster reaches.
	Address string
	// ID is what the plugin knows the object by, the same while it is the same object and another for one that was made
	// again under its name, such as a uid: at most MaxFoundIDBytes, and empty when the plugin says none. It says
	// nothing else to a host, which compares it.
	ID string
	// Reach is where it is reached from, ReachUnknown when the plugin does not know.
	Reach FoundReach
	// ObjectKind is the kind of object that it was found as, one of FoundSources.ReadKinds, and empty when the plugin
	// says none.
	ObjectKind string
}

// FoundReach is where a found source is reached from.
type FoundReach string

const (
	// ReachUnknown says nothing of where it is reached from, as a plugin built before the member does.
	ReachUnknown FoundReach = ""
	// ReachOutside is one that a host outside the connection can reach.
	ReachOutside FoundReach = "outside"
	// ReachInside is one that only the inside of the connection reaches, such as a service that only a cluster does. A
	// host offers no address for it.
	ReachInside FoundReach = "inside"
)

// FoundReaches returns every place that is said, in the order of their wire codes.
func FoundReaches() []FoundReach { return []FoundReach{ReachOutside, ReachInside} }

// Code returns the number of the place on the wire, and zero for a word that is none.
func (r FoundReach) Code() int { return codeOf(r, FoundReaches()) }

// FoundReachFromCode returns the place with the wire code, and ReachUnknown for a number that none has.
func FoundReachFromCode(code int) FoundReach { return wordOf(code, FoundReaches()) }

// Validate checks the request, and returns the refusal as an *Error, or nil.
func (r FindSourcesRequest) Validate() error {
	if err := checkConnection(r.Connection); err != nil {
		return err
	}
	if r.Deadline <= 0 || r.Deadline > MaxDeadline {
		return refuseFrame(RuleDuration, "the deadline is not above zero or is above its cap")
	}
	return nil
}

// Validate checks the answer against its caps, and returns the first refusal as an *Error of the rule RuleSetting, or
// nil.
func (f FoundSources) Validate() error {
	if len(f.Sources) > MaxFoundSourcesSent {
		return refuseFrame(RuleSetting, "there are more found sources than the cap allows")
	}
	if len(f.ReadKinds) > MaxFoundKinds {
		return refuseFrame(RuleSetting, "there are more read kinds than the cap allows")
	}
	for i := range f.ReadKinds {
		if err := checkFoundKind(f.ReadKinds[i]); err != nil {
			return refuse(RuleSetting, "readKinds", i, err.Detail)
		}
	}
	for i := range f.Sources {
		if err := checkFoundSource(&f.Sources[i]); err != nil {
			return refuse(RuleSetting, "sources", i, err.Detail)
		}
	}
	return nil
}

// Cleaned returns the answer with only what Validate takes. Each source that breaks a rule is left out, then those
// over MaxFoundSourcesSent, and either sets More. One bad name, which whoever may name a thing in the connection can
// write, takes no other source with it. A read kind that breaks a rule is left out, then those over MaxFoundKinds. The
// plugin's server and the client both do it. The answer that it is given is not changed.
func (f FoundSources) Cleaned() FoundSources {
	out := FoundSources{More: f.More}
	for _, kind := range f.ReadKinds {
		if checkFoundKind(kind) == nil && len(out.ReadKinds) < MaxFoundKinds {
			out.ReadKinds = append(out.ReadKinds, kind)
		}
	}
	for i := range f.Sources {
		if checkFoundSource(&f.Sources[i]) != nil {
			out.More = true
			continue
		}
		if len(out.Sources) == MaxFoundSourcesSent {
			out.More = true
			break
		}
		out.Sources = append(out.Sources, f.Sources[i])
	}
	return out
}

func checkFoundKind(kind string) *Error {
	if kind == "" {
		return refuseFrame(RuleSetting, "a read kind is empty")
	}
	if err := refuseProviderText(RuleSetting, "", "a kind of object", kind, MaxSettingNameBytes); err != nil {
		return err
	}
	if carriesSecret(kind) {
		return refuseFrame(RuleSetting, detailShapedHidden)
	}
	return nil
}

func checkFoundSource(s *FoundSource) *Error {
	if !validSettingName(s.Type) {
		return refuseFrame(RuleSetting, "the type of a found source is not the id of a type")
	}
	if s.Name == "" {
		return refuseFrame(RuleSetting, "a found source has no name")
	}
	if s.Reach != ReachUnknown && s.Reach.Code() == 0 {
		return refuseFrame(RuleSetting, "the reach of a found source is not a place that is said")
	}
	for _, text := range [...]struct {
		what, value string
		limit       int
	}{
		{"the type of a found source", s.Type, MaxSettingNameBytes},
		{"the name of a found source", s.Name, MaxDisplayBytes},
		{"the place of a found source", s.Where, MaxFoundWhereBytes},
		{"the address of a found source", s.Address, MaxSettingValueBytes},
		{"the id of a found source", s.ID, MaxFoundIDBytes},
		{"the kind of a found source", s.ObjectKind, MaxSettingNameBytes},
	} {
		if err := refuseProviderText(RuleSetting, "", text.what, text.value, text.limit); err != nil {
			return err
		}
		if carriesSecret(text.value) {
			return refuseFrame(RuleSetting, detailShapedHidden)
		}
	}
	if s.Address != "" && !validSettingURL(s.Address) {
		return refuseFrame(RuleSetting, "the address of a found source is not a URL of a place")
	}
	return nil
}

// ToProto returns the message of the request.
func (r FindSourcesRequest) ToProto() *signalspb.FindSourcesRequest {
	return &signalspb.FindSourcesRequest{Connection: r.Connection, DeadlineNs: int64(r.Deadline)}
}

// FindSourcesRequestFromProto returns the request that a message holds. It is what a host sent.
func FindSourcesRequestFromProto(m *signalspb.FindSourcesRequest) (FindSourcesRequest, error) {
	if m == nil {
		return FindSourcesRequest{}, refuseNoMessage("request")
	}
	return FindSourcesRequest{Connection: m.GetConnection(), Deadline: time.Duration(m.GetDeadlineNs())}, nil
}

// ToProto returns the message of the answer.
func (f FoundSources) ToProto() *signalspb.FindSourcesResponse {
	out := &signalspb.FindSourcesResponse{More: f.More, ReadKinds: f.ReadKinds}
	if len(f.Sources) > 0 {
		out.Sources = make([]*signalspb.FoundSource, len(f.Sources))
		for i, s := range f.Sources {
			out.Sources[i] = &signalspb.FoundSource{
				Type: s.Type, Name: s.Name, Where: s.Where, Address: s.Address, Id: s.ID,
				Reach: wireEnum[signalspb.FoundReach](s.Reach.Code()), ObjectKind: s.ObjectKind,
			}
		}
	}
	return out
}

// FoundSourcesFromProto returns the answer that a message holds. It is what a plugin sent.
func FoundSourcesFromProto(m *signalspb.FindSourcesResponse) (FoundSources, error) {
	switch {
	case m == nil:
		return FoundSources{}, refuseNoMessage("response")
	case len(m.GetSources()) > MaxFoundSourcesSent:
		return FoundSources{}, refuseCount("found sources")
	case len(m.GetReadKinds()) > readHeadroom*MaxFoundKinds:
		return FoundSources{}, refuseCount("read kinds")
	case holdsNil(m.GetSources()):
		return FoundSources{}, refuseNilElement()
	}
	out := FoundSources{More: m.GetMore(), ReadKinds: m.GetReadKinds()}
	if len(m.GetSources()) > 0 {
		out.Sources = make([]FoundSource, len(m.GetSources()))
		for i, s := range m.GetSources() {
			out.Sources[i] = FoundSource{
				Type: s.GetType(), Name: s.GetName(), Where: s.GetWhere(), Address: s.GetAddress(), ID: s.GetId(),
				Reach: FoundReachFromCode(int(s.GetReach())), ObjectKind: s.GetObjectKind(),
			}
		}
	}
	return out, nil
}
