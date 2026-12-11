package audit

import (
	"bytes"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/known/timestamppb"

	"github.com/omniviewdev/plugin-sdk/internal/auditwire"
)

func validateDescribe(r *DescribeRequest) error {
	if r == nil || len(r.SupportedMajors) == 0 || len(r.SupportedMajors) > auditwire.MaxMajors ||
		!unique(r.SupportedMajors) || slices.Contains(r.SupportedMajors, uint32(0)) ||
		r.Profile != nil && (!identifier(r.Profile.SourceId) || !identifier(r.Profile.ProfileId)) ||
		!knownFields(r.ProtoReflect()) {
		return ErrInvalidRequest
	}
	if !slices.Contains(r.SupportedMajors, uint32(Major)) {
		return ErrIncompatible
	}
	return nil
}

// ValidateDescription checks a decoded inventory or scoped profile receipt.
func ValidateDescription(r *DescribeRequest, d *Description) error {
	if err := validateDescribe(r); err != nil {
		return err
	}
	return validateDescription(r, d)
}

func validateDescription(r *DescribeRequest, d *Description) error {
	if d == nil || d.Major != Major || len(d.Sources) > auditwire.MaxSources {
		return ErrIncompatible
	}
	if p := r.Profile; p != nil {
		x := d.Profile
		if len(d.Sources) != 0 || x == nil || x.SourceId != p.SourceId || x.ProfileId != p.ProfileId ||
			!identifier(x.Revision) || !display(x.Label) || !scope(x.Scope) ||
			!sourceLimits(x.Modes, x.ResourceMatch, x.MaxRangeSeconds, x.MaxRows) ||
			!optionalText(x.ActorRealm, MaxIdentifierBytes) || slices.Contains(x.Modes, Mode_ACTOR_REF) && x.ActorRealm == "" {
			return ErrIncompatible
		}
	} else {
		if d.Profile != nil {
			return ErrIncompatible
		}
		for i, s := range d.Sources {
			if s == nil || !identifier(s.Id) || !display(s.Label) ||
				!sourceLimits(s.Modes, s.ResourceMatch, s.MaxRangeSeconds, s.MaxRows) {
				return ErrIncompatible
			}
			for _, previous := range d.Sources[:i] {
				if previous.Id == s.Id {
					return ErrIncompatible
				}
			}
		}
		if !validSetupInventory(d.Sources) {
			return ErrIncompatible
		}
	}
	if !knownFields(d.ProtoReflect()) || proto.Size(d) > MaxDescriptionBytes {
		return ErrIncompatible
	}
	return nil
}

func sourceLimits(modes []Mode, match MatchPrecision, maxSeconds, maxRows uint32) bool {
	if len(modes) == 0 || len(modes) > auditwire.MaxModes || !unique(modes) ||
		maxSeconds == 0 || maxSeconds > MaxRangeSeconds || maxRows == 0 || maxRows > MaxRows ||
		!matchPrecision(match) {
		return false
	}
	for _, mode := range modes {
		if mode != Mode_RESOURCE && mode != Mode_ACTOR_REF && mode != Mode_LITERAL_EXACT {
			return false
		}
	}
	return true
}

func validateQuery(r *QueryRequest) error {
	if r == nil || r.Major != Major || !identifier(r.SourceId) || !identifier(r.ProfileId) ||
		!identifier(r.ProfileRevision) || !scope(r.Scope) || !window(r.Window) ||
		!optionalText(r.SnapshotId, MaxIdentifierBytes) || (r.SnapshotId == "") != (len(r.Continuation) == 0) {
		return ErrInvalidRequest
	}
	if r.Limit == 0 || r.Limit > MaxRows || len(r.Continuation) > MaxCursorBytes ||
		r.Window.To.AsTime().Sub(r.Window.From.AsTime()).Seconds() > MaxRangeSeconds {
		return ErrResourceLimit
	}
	switch s := r.Selector.(type) {
	case *QueryRequest_Resource:
		if s == nil || !resource(s.Resource) || !includes(r.Scope, s.Resource) {
			return ErrInvalidRequest
		}
	case *QueryRequest_Actor:
		if s == nil || !actor(s.Actor, false) || s.Actor.Label != "" || s.Actor.SearchValue != "" {
			return ErrInvalidRequest
		}
	case *QueryRequest_Literal:
		if s == nil || s.Literal == nil || !identifier(s.Literal.Value) || !role(s.Literal.Role, false) {
			return ErrInvalidRequest
		}
	default:
		return ErrInvalidRequest
	}
	if !knownFields(r.ProtoReflect()) {
		return ErrInvalidRequest
	}
	if proto.Size(r) > MaxRequestBytes {
		return ErrResourceLimit
	}
	return nil
}

// ValidatePage checks a decoded reply against its exact query. It does not
// replace caller and resource admission or verify a provider's source claim.
func ValidatePage(r *QueryRequest, p *Page) error {
	if err := validateQuery(r); err != nil {
		return err
	}
	if err := validatePage(r, p); err != nil {
		return err
	}
	if !knownFields(p.ProtoReflect()) || proto.Size(p) > MaxPageBytes {
		return ErrInvalidEvidence
	}
	return nil
}

func validatePage(r *QueryRequest, p *Page) error {
	if p == nil || p.SourceId != r.SourceId || p.ProfileId != r.ProfileId || p.ProfileRevision != r.ProfileRevision ||
		!identifier(p.SnapshotId) || len(p.Continuation) > MaxCursorBytes || len(p.Rows) > int(r.Limit) ||
		!coverage(r.Window, p.Coverage) || len(p.Continuation) > 0 && bytes.Equal(r.Continuation, p.Continuation) {
		return ErrInvalidEvidence
	}
	if r.SnapshotId != "" && p.SnapshotId != r.SnapshotId {
		return ErrResetRequired
	}
	var previous *Evidence
	seen := make(map[string]struct{}, len(p.Rows))
	for _, row := range p.Rows {
		if !evidence(r, row, previous) {
			return ErrInvalidEvidence
		}
		if _, duplicate := seen[row.Key]; duplicate {
			return ErrInvalidEvidence
		}
		seen[row.Key] = struct{}{}
		previous = row
	}
	return nil
}

func evidence(r *QueryRequest, e, previous *Evidence) bool {
	if e == nil || !identifier(e.Key) || !timestamp(e.Time) || timeCompare(e.Time, r.Window.From) < 0 ||
		timeCompare(e.Time, r.Window.To) >= 0 || e.TimePrecision < TimePrecision_NANOSECOND || e.TimePrecision > TimePrecision_SECOND ||
		!identifier(e.Stage) || !identifier(e.Action) || e.Phase < Phase_ATTEMPT || e.Phase > Phase_UNCLASSIFIED ||
		e.Outcome < Outcome_UNKNOWN || e.Outcome > Outcome_FAILED || len(e.Actors) > auditwire.MaxActors ||
		!resource(e.Target) || !includes(r.Scope, e.Target) || !matchPrecision(e.Match) ||
		e.Match == MatchPrecision_INCARNATION && e.Target.Incarnation == "" ||
		e.Locator == nil || !identifier(e.Locator.Kind) || !identifier(e.Locator.Ref) ||
		strings.ContainsAny(e.Locator.Ref, "/\\") ||
		!optionalText(e.CorrelationId, MaxIdentifierBytes) || !optionalText(e.Subresource, MaxIdentifierBytes) {
		return false
	}
	if previous != nil {
		c := timeCompare(previous.Time, e.Time)
		if c < 0 || c == 0 && previous.Key >= e.Key {
			return false
		}
	}
	var roles uint8
	for _, a := range e.Actors {
		if !actor(a, true) || roles&(1<<a.Role) != 0 {
			return false
		}
		roles |= 1 << a.Role
	}
	if target := r.GetResource(); target != nil {
		return target.Provider == e.Target.Provider && target.Authority == e.Target.Authority &&
			target.Type == e.Target.Type && target.Scope == e.Target.Scope && target.Id == e.Target.Id &&
			(e.Match != MatchPrecision_INCARNATION || target.Incarnation == e.Target.Incarnation)
	}
	if a := r.GetActor(); a != nil {
		return slices.ContainsFunc(e.Actors, func(result *ActorRef) bool {
			return (a.Role == 0 || result.Role == a.Role) && result.Realm == a.Realm && result.Subject == a.Subject
		})
	}
	literal := r.GetLiteral()
	return slices.ContainsFunc(e.Actors, func(result *ActorRef) bool {
		return (literal.Role == 0 || result.Role == literal.Role) && result.SearchValue == literal.Value
	})
}

func coverage(requested *Window, c *Coverage) bool {
	if c == nil || !window(c.Requested) || !within(requested, c.Requested) || !within(c.Requested, requested) ||
		len(c.Attested) > auditwire.MaxIntervals || len(c.Gaps) > auditwire.MaxIntervals ||
		len(c.Attested)+len(c.Gaps) == 0 || c.Watermark != nil && !timestamp(c.Watermark) {
		return false
	}
	for _, w := range c.Attested {
		if !window(w) || !within(requested, w) {
			return false
		}
	}
	for _, g := range c.Gaps {
		if g == nil || g.Reason < GapReason_UNKNOWN || g.Reason > GapReason_QUERY_BUDGET ||
			!window(g.Window) || !within(requested, g.Window) {
			return false
		}
	}
	return true
}

func identifier(s string) bool { return s != "" && optionalText(s, MaxIdentifierBytes) }
func display(s string) bool    { return s != "" && optionalText(s, MaxProjectionBytes) }

func optionalText(s string, limit int) bool {
	if len(s) > limit || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

func scope(s *Scope) bool {
	if s == nil || !display(s.Authority) || len(s.Types) == 0 || len(s.Types) > auditwire.MaxScopeValues ||
		len(s.Scopes) > auditwire.MaxScopeValues || len(s.Scopes) == 0 && !s.IncludeUnscoped ||
		!unique(s.Types) || !unique(s.Scopes) {
		return false
	}
	for _, t := range s.Types {
		if !display(t) {
			return false
		}
	}
	for _, scope := range s.Scopes {
		if !display(scope) {
			return false
		}
	}
	return true
}

func includes(s *Scope, r *ResourceRef) bool {
	return s.Authority == r.Authority && slices.Contains(s.Types, r.Type) &&
		(r.Scope == "" && s.IncludeUnscoped || r.Scope != "" && slices.Contains(s.Scopes, r.Scope))
}

func resource(r *ResourceRef) bool {
	return r != nil && identifier(r.Provider) && display(r.Authority) && display(r.Type) && display(r.Id) &&
		optionalText(r.Scope, MaxProjectionBytes) && optionalText(r.Incarnation, MaxProjectionBytes)
}

func actor(a *ActorRef, requiredRole bool) bool {
	return a != nil && identifier(a.Realm) && identifier(a.Subject) && role(a.Role, requiredRole) &&
		optionalText(a.Label, MaxProjectionBytes) && optionalText(a.SearchValue, MaxIdentifierBytes)
}

func role(r ActorRole, required bool) bool {
	return !required && r == 0 || r >= ActorRole_INITIATING && r <= ActorRole_EFFECTIVE
}

func matchPrecision(p MatchPrecision) bool {
	return p == MatchPrecision_ADDRESS || p == MatchPrecision_INCARNATION
}

func timestamp(t *timestamppb.Timestamp) bool { return t != nil && t.CheckValid() == nil }
func window(w *Window) bool {
	return w != nil && timestamp(w.From) && timestamp(w.To) && timeCompare(w.From, w.To) < 0
}

func within(outer, inner *Window) bool {
	return timeCompare(outer.From, inner.From) <= 0 && timeCompare(inner.To, outer.To) <= 0
}

func timeCompare(a, b *timestamppb.Timestamp) int {
	switch {
	case a.Seconds < b.Seconds:
		return -1
	case a.Seconds > b.Seconds:
		return 1
	default:
		return int(a.Nanos - b.Nanos)
	}
}

func unique[T comparable](values []T) bool {
	for i, value := range values {
		if slices.Contains(values[:i], value) {
			return false
		}
	}
	return true
}

func knownFields(m protoreflect.Message) bool {
	if len(m.GetUnknown()) != 0 {
		return false
	}
	valid := true
	m.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Kind() == protoreflect.MessageKind {
			if field.IsList() {
				list := value.List()
				for i := range list.Len() {
					if !knownFields(list.Get(i).Message()) {
						valid = false
						break
					}
				}
			} else {
				valid = knownFields(value.Message())
			}
		}
		return valid
	})
	return valid
}
