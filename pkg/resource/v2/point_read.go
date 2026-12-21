package resourcev2

import "slices"

// ScopeForPointRead is ScopeForAddress with the dimension that selects an ID
// (Dimension.SelectsID) narrowed to oneOf [address.ID]: the scope of a source
// that reads the one record at address and nothing else. For a type that
// declares no such dimension it is ScopeForAddress, whose selection-only
// dimensions stay any, so the caller reads the collection that holds the record
// as before. Like ScopeForAddress it does not authorize: the caller admits access
// to the scope it returns.
func ScopeForPointRead(address ResourceAddress, descriptor ResourceType) (QueryScope, error) {
	scope, err := ScopeForAddress(address, descriptor)
	if err != nil {
		return nil, err
	}
	// ScopeForAddress holds one constraint per query dimension, in their order.
	for i, dimension := range descriptor.QueryDimensions {
		if dimension.SelectsID {
			values := []string{address.ID}
			scope[i] = ScopeConstraint{Dimension: dimension.Name, Match: ScopeOneOf, Values: &values}
		}
	}
	return scope, nil
}

// PointReadAddress reports whether target names one record by its ID, and that
// record's address. It does when descriptor declares a dimension that selects an
// ID (Dimension.SelectsID) and target's scope selects exactly one value on it and
// on each identity dimension and leaves every other query dimension any: the
// scope ScopeForPointRead builds. Any other scope names a collection.
func PointReadAddress(target ReadTarget, descriptor ResourceType) (ResourceAddress, bool) {
	if !slices.ContainsFunc(descriptor.QueryDimensions, func(d Dimension) bool { return d.SelectsID }) {
		return ResourceAddress{}, false
	}
	address := ResourceAddress{
		Provider: target.Provider, Authority: target.Authority, Type: target.Type,
		Scope: make([]ScopeEntry, 0, len(descriptor.IdentityDimensions)),
	}
	for _, dimension := range descriptor.QueryDimensions {
		constraint := scopeConstraint(target.Scope, dimension.Name)
		if constraint == nil {
			return ResourceAddress{}, false
		}
		identity := slices.ContainsFunc(descriptor.IdentityDimensions, func(d Dimension) bool {
			return d.Name == dimension.Name
		})
		if !dimension.SelectsID && !identity {
			if constraint.Match != ScopeAny {
				return ResourceAddress{}, false
			}
			continue
		}
		if constraint.Match != ScopeOneOf || constraint.Values == nil || len(*constraint.Values) != 1 {
			return ResourceAddress{}, false
		}
		value := (*constraint.Values)[0]
		if dimension.SelectsID {
			address.ID = value
		} else {
			address.Scope = append(address.Scope, ScopeEntry{Dimension: dimension.Name, Value: value})
		}
	}
	if ValidateAddress(address, descriptor.IdentityDimensions) != nil {
		return ResourceAddress{}, false
	}
	return address, true
}

// validateSelectsID holds Dimension.SelectsID to its rules: never on an identity
// dimension, on at most one query dimension, and only on a type whose identity
// dimensions are all query dimensions, so that a point scope carries the whole
// address of the record it names.
func validateSelectsID(t *ResourceType) error {
	isIdentity := func(name string) bool {
		return slices.ContainsFunc(t.IdentityDimensions, func(d Dimension) bool { return d.Name == name })
	}
	for _, dimension := range t.IdentityDimensions {
		if dimension.SelectsID {
			return invalid("identity dimension selects an id")
		}
	}
	selects := false
	for _, dimension := range t.QueryDimensions {
		if !dimension.SelectsID {
			continue
		}
		if selects {
			return invalid("more than one dimension selects an id")
		}
		if isIdentity(dimension.Name) {
			return invalid("identity dimension selects an id")
		}
		selects = true
	}
	if !selects {
		return nil
	}
	for _, dimension := range t.IdentityDimensions {
		if !slices.ContainsFunc(t.QueryDimensions, func(d Dimension) bool { return d.Name == dimension.Name }) {
			return invalid("a type that selects an id leaves an identity dimension out of its query")
		}
	}
	return nil
}

// pointObservations returns the observations of point, on a slice of their own
// when any other is dropped; the provider's slice is never modified.
func pointObservations(point ResourceAddress, observations []SourceObservation) []SourceObservation {
	keep := 0
	for i := range observations {
		if sameAddress(observations[i].Record.Reference.Address, point) {
			keep++
		}
	}
	if keep == len(observations) {
		return observations
	}
	out := make([]SourceObservation, 0, keep)
	for i := range observations {
		if sameAddress(observations[i].Record.Reference.Address, point) {
			out = append(out, observations[i])
		}
	}
	return out
}

// pointChanges returns the changes of point, on a slice of their own when any
// other is dropped; the provider's slice is never modified. A change without the
// member that names its record is kept, for the emitter to refuse.
func pointChanges(point ResourceAddress, changes []SourceChange) []SourceChange {
	of := func(change SourceChange) bool {
		switch {
		case change.Kind == SourceChangeUpsert && change.Observation != nil:
			return sameAddress(change.Observation.Record.Reference.Address, point)
		case change.Kind == SourceChangeRemove && change.Reference != nil:
			return sameAddress(change.Reference.Address, point)
		default:
			return true
		}
	}
	keep := 0
	for i := range changes {
		if of(changes[i]) {
			keep++
		}
	}
	if keep == len(changes) {
		return changes
	}
	out := make([]SourceChange, 0, keep)
	for i := range changes {
		if of(changes[i]) {
			out = append(out, changes[i])
		}
	}
	return out
}
