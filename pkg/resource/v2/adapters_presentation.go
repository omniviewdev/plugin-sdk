package resourcev2

import (
	"maps"
	"slices"

	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// toTypePresentation encodes a type's presentation. The result owns its storage.
func toTypePresentation(v *TypePresentation) *resourcepb.TypePresentation {
	if v == nil {
		return nil
	}
	p := &resourcepb.TypePresentation{
		CreatedField: toFieldPath(v.CreatedField),
		StatusField:  toFieldPath(v.StatusField),
		LeavingField: toFieldPath(v.LeavingField),
		Group:        v.Group,
		List:         string(v.List),
	}
	if len(v.Columns) > 0 {
		p.Columns = make([]*resourcepb.ColumnHint, len(v.Columns))
		for i := range v.Columns {
			c := &v.Columns[i]
			p.Columns[i] = &resourcepb.ColumnHint{
				Id: c.ID, Title: c.Title, Path: toFieldPath(c.Path), Cell: string(c.Cell),
				// Validation admits 0 and 1 only.
				Priority:    int32(c.Priority), // #nosec G115 -- bounded by validateColumn.
				Description: c.Description,
			}
		}
	}
	if len(v.StatusRoles) > 0 {
		// In word order, so one declaration always encodes to the same bytes.
		p.StatusRoles = make([]*resourcepb.StatusRole, 0, len(v.StatusRoles))
		for _, word := range slices.Sorted(maps.Keys(v.StatusRoles)) {
			p.StatusRoles = append(p.StatusRoles, &resourcepb.StatusRole{Word: word, Role: v.StatusRoles[word]})
		}
	}
	if c := v.ConditionsField; c != nil {
		p.ConditionsField = &resourcepb.ConditionsHint{
			Path: toFieldPath(c.Path), Type: c.Type, Status: c.Status, Reason: c.Reason, Message: c.Message, Time: c.Time,
			WithoutStatus: c.WithoutStatus,
		}
	}
	if len(v.StatusConditions) > 0 {
		p.StatusConditions = make([]*resourcepb.StatusCondition, len(v.StatusConditions))
		for i, c := range v.StatusConditions {
			p.StatusConditions[i] = &resourcepb.StatusCondition{Type: c.Type, TrueWord: c.True, FalseWord: c.False}
		}
	}
	if len(v.ReadOnlyPaths) > 0 {
		p.ReadOnlyPaths = make([]*resourcepb.FieldPath, len(v.ReadOnlyPaths))
		for i, path := range v.ReadOnlyPaths {
			p.ReadOnlyPaths[i] = &resourcepb.FieldPath{Segments: copyStrings(path)}
		}
	}
	return p
}

// toFieldPath encodes a path that may be unset: an empty path is no message.
func toFieldPath(v FieldPath) *resourcepb.FieldPath {
	if len(v) == 0 {
		return nil
	}
	return &resourcepb.FieldPath{Segments: copyStrings(v)}
}

// typePresentation decodes a type's presentation for a host. A block that breaks a
// rule, or a bound of a count, is dropped and counted, and the type and the catalog
// it is in are kept: the rules of the block are an author's to keep, and a host that
// refused the whole catalog would cost the person every other type of the plugin
// because of one block. The result owns its storage.
func (d *adapterDecoder) typePresentation(p *resourcepb.TypePresentation) *TypePresentation {
	if p == nil {
		return nil
	}
	block := adapterDecoder{}
	v := block.presentation(p)
	if block.err != nil || v == nil || v.Validate() != nil {
		d.droppedPresentations++
		return nil
	}
	return v
}

// plural reads the plural of a type for a host: one that breaks a rule is dropped alone and counted, as a block of
// presentation is.
func (d *adapterDecoder) plural(plural string) string {
	if validatePlural(plural) != nil {
		d.droppedPlurals++
		return ""
	}
	return plural
}

// presentation decodes a block, recording in d the first malformed part. A count
// over its bound is refused before the list it counts is built.
func (d *adapterDecoder) presentation(p *resourcepb.TypePresentation) *TypePresentation {
	switch {
	case len(p.GetColumns()) > MaxPresentationColumns:
		d.err = limited("presentation declares too many columns")
		return nil
	case len(p.GetStatusRoles()) > MaxPresentationStatusRoles:
		d.err = limited("presentation declares too many status words")
		return nil
	case len(p.GetReadOnlyPaths()) > MaxPresentationReadOnlyPaths:
		d.err = limited("presentation declares too many read-only paths")
		return nil
	case len(p.GetStatusConditions()) > MaxPresentationStatusConditions:
		d.err = limited("presentation declares too many status conditions")
		return nil
	}
	v := &TypePresentation{
		CreatedField:     d.fieldPath(p.GetCreatedField()),
		StatusField:      d.fieldPath(p.GetStatusField()),
		LeavingField:     d.fieldPath(p.GetLeavingField()),
		Columns:          d.columnHints(p.GetColumns()),
		StatusRoles:      d.statusRoles(p.GetStatusRoles()),
		StatusConditions: d.statusConditions(p.GetStatusConditions()),
		ReadOnlyPaths:    d.readOnlyPaths(p.GetReadOnlyPaths()),
		Group:            p.GetGroup(),
		List:             ListMode(p.GetList()),
	}
	if c := p.GetConditionsField(); c != nil {
		v.ConditionsField = &ConditionsHint{
			Path: d.fieldPath(c.GetPath()), Type: c.GetType(), Status: c.GetStatus(), Reason: c.GetReason(),
			Message: c.GetMessage(), Time: c.GetTime(), WithoutStatus: c.GetWithoutStatus(),
		}
	}
	if d.err != nil {
		return nil
	}
	return v
}

func (d *adapterDecoder) columnHints(p []*resourcepb.ColumnHint) []ColumnHint {
	if len(p) == 0 || d.err != nil {
		return nil
	}
	v := make([]ColumnHint, len(p))
	for i, c := range p {
		if c == nil {
			d.fail("missing column hint")
			return nil
		}
		v[i] = ColumnHint{
			ID: c.GetId(), Title: c.GetTitle(), Path: d.fieldPath(c.GetPath()), Cell: CellKind(c.GetCell()),
			Priority: int(c.GetPriority()), Description: c.GetDescription(),
		}
	}
	return v
}

func (d *adapterDecoder) statusRoles(p []*resourcepb.StatusRole) map[string]string {
	if len(p) == 0 || d.err != nil {
		return nil
	}
	v := make(map[string]string, len(p))
	for _, entry := range p {
		if entry == nil {
			d.fail("missing status role")
			return nil
		}
		if _, repeated := v[entry.GetWord()]; repeated {
			d.fail("presentation declares a status word twice")
			return nil
		}
		v[entry.GetWord()] = entry.GetRole()
	}
	return v
}

func (d *adapterDecoder) statusConditions(p []*resourcepb.StatusCondition) []StatusCondition {
	if len(p) == 0 || d.err != nil {
		return nil
	}
	v := make([]StatusCondition, len(p))
	for i, c := range p {
		if c == nil {
			d.fail("missing status condition")
			return nil
		}
		v[i] = StatusCondition{Type: c.GetType(), True: c.GetTrueWord(), False: c.GetFalseWord()}
	}
	return v
}

func (d *adapterDecoder) readOnlyPaths(p []*resourcepb.FieldPath) []FieldPath {
	if len(p) == 0 || d.err != nil {
		return nil
	}
	v := make([]FieldPath, len(p))
	for i, path := range p {
		if path == nil {
			d.fail("missing read-only path")
			return nil
		}
		v[i] = d.fieldPath(path)
	}
	return v
}

// fieldPath decodes a path, refusing too many segments before copying them. A
// missing message and one with no segments are both an unset path.
func (d *adapterDecoder) fieldPath(p *resourcepb.FieldPath) FieldPath {
	if len(p.GetSegments()) == 0 {
		return nil
	}
	if len(p.GetSegments()) > MaxFieldPathSegments {
		d.err = limited("presentation path has too many segments")
		return nil
	}
	return copyStrings(p.GetSegments())
}
