package action

import (
	"cmp"
	"errors"
	"slices"
	"strconv"
	"unicode/utf8"
)

const (
	MaxAffectedFrameBytes = 64 << 10 // Raw and compact JSON bytes per frame.
	MaxAffectedResources  = 256      // Resource receipts per data frame.

	DispositionAccepted  = "accepted"  // The native mutation was accepted.
	DispositionUncertain = "uncertain" // Dispatch may have caused the mutation.
)

// AffectedScope is one literal identity dimension. An empty value is allowed.
type AffectedScope struct {
	Dimension string `json:"dimension"`
	Value     string `json:"value"`
}

// AffectedResource is a receipt for a native resource incarnation. It carries
// no provider, route, or authority. Scope is ordered by distinct dimensions.
type AffectedResource struct {
	Type        string          `json:"type"`
	Scope       []AffectedScope `json:"scope"`
	ID          string          `json:"id"`
	Incarnation string          `json:"incarnation"`
	Disposition string          `json:"disposition"`
}

// AffectedFrame carries receipts for distinct identities or a final watermark.
// A data frame has resources and Final is false. A watermark has no resources
// and Final is true. A watermark alone reports no affected resources.
type AffectedFrame struct {
	Sequence  uint32             `json:"sequence"`
	Resources []AffectedResource `json:"resources"`
	Final     bool               `json:"final"`
}

// AffectedSequence validates the affected frames of one stream. Its zero value
// expects sequence 1. It does not retain receipts or validate other event types.
type AffectedSequence struct {
	last     uint32
	complete bool
}

// Accept admits the next frame in sequence. It leaves s unchanged on failure.
func (s *AffectedSequence) Accept(frame *AffectedFrame) error {
	if s.complete {
		return errors.New("affected frame follows final watermark")
	}
	if frame == nil || frame.Sequence == 0 || frame.Sequence-1 != s.last {
		return errors.New("affected frame is missing or out of sequence")
	}
	if _, err := frame.jsonSize(); err != nil {
		return err
	}
	s.last = frame.Sequence
	s.complete = frame.Final
	return nil
}

// Complete reports whether s accepted an explicit final watermark. A stream
// with no affected frames makes no claim about affected resource coverage.
func (s *AffectedSequence) Complete() bool { return s.complete }

func (f *AffectedFrame) validateShape() error {
	if f.Sequence == 0 {
		return errors.New("affected frame sequence must be positive")
	}
	if len(f.Resources) > MaxAffectedResources {
		return limitError("affected frame exceeds resource count")
	}
	if f.Final != (len(f.Resources) == 0) {
		return errors.New("only a final affected frame has no resources")
	}
	return nil
}

func (f *AffectedFrame) jsonSize() (int, error) {
	if err := f.validateShape(); err != nil {
		return 0, err
	}
	var sequence [10]byte // Maximum decimal width of a uint32.
	frame := actionContainer()
	frame.member("sequence", actionAtom(len(strconv.AppendUint(sequence[:0], uint64(f.Sequence), 10))))
	frame.member("resources", actionContainer())
	frame.member("final", actionBool(f.Final))
	size := frame.bytes

	for i := range f.Resources {
		if i != 0 {
			size++ // Comma between resource objects.
		}
		n, err := affectedResourceSize(&f.Resources[i], MaxAffectedFrameBytes-size)
		if err != nil {
			return 0, err
		}
		size += n
	}
	return size, validateAffectedIdentities(f.Resources)
}

func validateAffectedIdentities(resources []AffectedResource) error {
	if len(resources) < 2 {
		return nil
	}
	// Sort references only. The producer's resource order stays intact.
	var identities [MaxAffectedResources]*AffectedResource
	ordered := identities[:len(resources)]
	for i := range resources {
		ordered[i] = &resources[i]
	}
	slices.SortFunc(ordered, compareAffectedIdentity)
	for i := 1; i < len(ordered); i++ {
		if compareAffectedIdentity(ordered[i-1], ordered[i]) == 0 {
			return errors.New("duplicate affected resource identity")
		}
	}
	return nil
}

func (r *AffectedResource) validateFields() error {
	if r.Type == "" || r.ID == "" || r.Incarnation == "" {
		return errors.New("affected resource requires type, ID, and incarnation")
	}
	if r.Disposition != DispositionAccepted && r.Disposition != DispositionUncertain {
		return errors.New("invalid affected resource disposition")
	}
	return nil
}

func validateAffectedDimension(dimension, previous string) error {
	if dimension <= previous {
		return errors.New("affected scope dimensions must be nonempty and strictly ordered")
	}
	return nil
}

func affectedResourceSize(r *AffectedResource, budget int) (int, error) {
	if err := r.validateFields(); err != nil {
		return 0, err
	}
	size := actionContainer()
	size.member("disposition", actionAtom(len(r.Disposition)+2))
	for _, field := range [...]struct{ key, value string }{
		{"type", r.Type}, {"id", r.ID}, {"incarnation", r.Incarnation},
	} {
		if err := addAffectedText(&size, field.key, field.value, budget); err != nil {
			return 0, err
		}
	}

	scope := actionContainer()
	scopeBudget := budget - size.bytes - len(`,"scope":`)
	previous := ""
	for _, entry := range r.Scope {
		if err := validateAffectedDimension(entry.Dimension, previous); err != nil {
			return 0, err
		}
		previous = entry.Dimension
		pair := actionContainer()
		if err := addAffectedText(&pair, "dimension", entry.Dimension, scopeBudget-scope.bytes); err != nil {
			return 0, err
		}
		if err := addAffectedText(&pair, "value", entry.Value, scopeBudget-scope.bytes); err != nil {
			return 0, err
		}
		scope.element(pair)
	}
	size.member("scope", scope)
	if size.bytes > budget {
		return 0, limitError("affected frame exceeds byte budget")
	}
	return size.bytes, nil
}

func addAffectedText(obj *actionFootprint, key, value string, budget int) error {
	if len(value) > budget-obj.bytes {
		return limitError("affected frame exceeds byte budget")
	}
	if !utf8.ValidString(value) {
		return errors.New("invalid affected resource UTF-8")
	}
	obj.member(key, actionText(value))
	if obj.bytes > budget {
		return limitError("affected frame exceeds byte budget")
	}
	return nil
}

func compareAffectedIdentity(a, b *AffectedResource) int {
	if order := cmp.Compare(a.Type, b.Type); order != 0 {
		return order
	}
	if order := cmp.Compare(a.ID, b.ID); order != 0 {
		return order
	}
	if order := cmp.Compare(a.Incarnation, b.Incarnation); order != 0 {
		return order
	}
	return slices.CompareFunc(a.Scope, b.Scope, func(a, b AffectedScope) int {
		if order := cmp.Compare(a.Dimension, b.Dimension); order != 0 {
			return order
		}
		return cmp.Compare(a.Value, b.Value)
	})
}
