package plugin

import (
	"github.com/omniviewdev/plugin-sdk/pkg/link"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// catalogArenas holds one backing array per element type of a catalog. A copy
// counts every slice first, allocates each array once, and hands out capped
// subslices, so appending to one copied slice never writes into its neighbor.
type catalogArenas struct {
	types     []resourcev2.ResourceType
	dims      []resourcev2.Dimension
	reps      []resourcev2.Representation
	caps      []resourcev2.Capability
	scopes    []resourcev2.ScopeConstraint
	scopeVals [][]string // targets of ScopeConstraint.Values
	queries   []resourcev2.NativeQueryDescriptor
	facts     []resourcev2.FactField
	envs      []resourcev2.EnvironmentIdentity
	keys      []link.KeyField
	conds     []link.KeyCondition
	hints     []resourcev2.NativeAuthorityHint
	histories []resourcev2.HistoryPolicy
	kinds     []link.KindSpec
	connKeys  []link.ConnectionKey
	strs      []string
}

// carve copies src into the next len(src) slots of *arena. Nil stays nil and a
// non-nil empty slice stays non-nil and empty.
func carve[T any](arena *[]T, src []T) []T {
	if src == nil {
		return nil
	}
	n := len(src)
	if n == 0 {
		return []T{}
	}
	out := (*arena)[:n:n]
	*arena = (*arena)[n:]
	copy(out, src)
	return out
}

// cloneTransportCatalog returns a deep, caller-owned copy of in that shares no
// memory with it. It preserves nil versus empty slices and pointers.
func cloneTransportCatalog(in resourcev2.Catalog) resourcev2.Catalog {
	var a catalogArenas
	a.reserve(&in)

	out := in
	out.Coverage.Paths = carve(&a.strs, in.Coverage.Paths)
	out.KeyKinds = carve(&a.kinds, in.KeyKinds)
	out.ConnectionKeys = carve(&a.connKeys, in.ConnectionKeys)
	out.Unread = carve(&a.strs, in.Unread)
	out.Types = carve(&a.types, in.Types)
	for i := range out.Types {
		a.fillType(&out.Types[i])
	}
	return out
}

// reserve sizes every arena for one catalog.
func (a *catalogArenas) reserve(in *resourcev2.Catalog) {
	nStr := len(in.Coverage.Paths) + len(in.Unread)
	nKinds, nConn := len(in.KeyKinds), len(in.ConnectionKeys)
	var nDim, nRep, nCap, nScope, nScopeVals, nQ, nFact, nEnv, nKey, nCond, nHint, nHist int
	scope := func(s resourcev2.QueryScope) {
		nScope += len(s)
		for i := range s {
			if v := s[i].Values; v != nil {
				nScopeVals++
				nStr += len(*v)
			}
		}
	}
	for i := range in.Types {
		t := &in.Types[i]
		nDim += len(t.IdentityDimensions) + len(t.QueryDimensions)
		nRep += len(t.Representations)
		nCap += len(t.Capabilities)
		for j := range t.Capabilities {
			scope(t.Capabilities[j].Scope)
		}
		nQ += len(t.NativeQueries)
		nFact += len(t.Facts)
		nStr += len(t.Links) + len(t.ShortNames) + len(t.Categories) + len(t.Keywords)
		nEnv += len(t.Environment)
		nKey += len(t.Keys)
		for j := range t.Keys {
			if c := t.Keys[j].When; c != nil {
				nCond++
				nStr += len(c.Values)
			}
		}
		if t.NativeAuthorityHint != nil {
			nHint++
		}
		if t.History != nil {
			nHist++
			nStr += len(t.History.WithholdLabelValues)
		}
	}
	a.types = make([]resourcev2.ResourceType, len(in.Types))
	a.dims = make([]resourcev2.Dimension, nDim)
	a.reps = make([]resourcev2.Representation, nRep)
	a.caps = make([]resourcev2.Capability, nCap)
	a.scopes = make([]resourcev2.ScopeConstraint, nScope)
	a.scopeVals = make([][]string, nScopeVals)
	a.queries = make([]resourcev2.NativeQueryDescriptor, nQ)
	a.facts = make([]resourcev2.FactField, nFact)
	a.envs = make([]resourcev2.EnvironmentIdentity, nEnv)
	a.keys = make([]link.KeyField, nKey)
	a.conds = make([]link.KeyCondition, nCond)
	a.hints = make([]resourcev2.NativeAuthorityHint, nHint)
	a.histories = make([]resourcev2.HistoryPolicy, nHist)
	a.kinds = make([]link.KindSpec, nKinds)
	a.connKeys = make([]link.ConnectionKey, nConn)
	a.strs = make([]string, nStr)
}

// fillType replaces every reference held by t, a shallow copy of the source
// type, with arena-backed copies.
func (a *catalogArenas) fillType(t *resourcev2.ResourceType) {
	t.IdentityDimensions = carve(&a.dims, t.IdentityDimensions)
	t.QueryDimensions = carve(&a.dims, t.QueryDimensions)
	t.Representations = carve(&a.reps, t.Representations)
	t.Facts = carve(&a.facts, t.Facts)
	t.Links = carve(&a.strs, t.Links)
	t.ShortNames = carve(&a.strs, t.ShortNames)
	t.Categories = carve(&a.strs, t.Categories)
	t.Keywords = carve(&a.strs, t.Keywords)
	t.Environment = carve(&a.envs, t.Environment)

	t.Capabilities = carve(&a.caps, t.Capabilities)
	for i := range t.Capabilities {
		t.Capabilities[i].Scope = a.scope(t.Capabilities[i].Scope)
	}

	t.NativeQueries = carve(&a.queries, t.NativeQueries)
	for i := range t.NativeQueries {
		t.NativeQueries[i].InputSchema = t.NativeQueries[i].InputSchema.Clone()
	}

	t.Keys = carve(&a.keys, t.Keys)
	for i := range t.Keys {
		if c := t.Keys[i].When; c != nil {
			slot := &a.conds[0]
			a.conds = a.conds[1:]
			*slot = *c
			slot.Values = carve(&a.strs, c.Values)
			t.Keys[i].When = slot
		}
	}

	if h := t.NativeAuthorityHint; h != nil {
		slot := &a.hints[0]
		a.hints = a.hints[1:]
		*slot = *h
		t.NativeAuthorityHint = slot
	}
	if h := t.History; h != nil {
		slot := &a.histories[0]
		a.histories = a.histories[1:]
		*slot = *h
		slot.WithholdLabelValues = carve(&a.strs, h.WithholdLabelValues)
		t.History = slot
	}
	// A presentation is rare and holds its paths in one array of its own, so it is
	// copied by itself rather than counted into the arenas.
	t.Presentation = t.Presentation.Clone()
}

// scope copies one query scope, preserving a nil scope and nonnil empty Values.
func (a *catalogArenas) scope(in resourcev2.QueryScope) resourcev2.QueryScope {
	out := resourcev2.QueryScope(carve(&a.scopes, in))
	for i := range out {
		if v := out[i].Values; v != nil {
			slot := &a.scopeVals[0]
			a.scopeVals = a.scopeVals[1:]
			*slot = carve(&a.strs, *v)
			out[i].Values = slot
		}
	}
	return out
}
