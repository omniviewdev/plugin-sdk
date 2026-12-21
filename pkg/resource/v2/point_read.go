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
// ID (Dimension.SelectsID) and target's scope selects exactly one distinct value
// on it and on each identity dimension (a value given twice is one value, as on
// the wire) and leaves every other query dimension any: the scope
// ScopeForPointRead builds. Any other scope names a collection.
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
		value, ok := oneDistinct(constraint)
		if !ok {
			return ResourceAddress{}, false
		}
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

// oneDistinct returns the one distinct value a oneOf selects.
func oneDistinct(constraint *ScopeConstraint) (string, bool) {
	if constraint.Match != ScopeOneOf || constraint.Values == nil || len(*constraint.Values) == 0 {
		return "", false
	}
	values := *constraint.Values
	for _, value := range values[1:] {
		if value != values[0] {
			return "", false
		}
	}
	return values[0], true
}

// checkPointRead refuses a point read whose target does not name exactly its
// Point for descriptor.
func checkPointRead(request SourceOpenRequest, descriptor ResourceType) error {
	address, ok := PointReadAddress(request.Target, descriptor)
	if !ok || !sameAddress(address, *request.Point) {
		return NewError("INVALID_REQUEST", "The source scope does not name the point it reads.")
	}
	return nil
}

// AdmitPointRead admits a source open that reads one record (request.Point)
// against catalog: the type declares a read by ID for the point's own scope, and
// for a source that follows, updates for it too, and the target's scope names
// exactly the point. A type without a read by ID refuses it with UNSUPPORTED: a
// point read is never served as a list. It returns the admitted type.
func AdmitPointRead(catalog Catalog, request SourceOpenRequest) (ResourceType, error) {
	if request.Point == nil {
		return ResourceType{}, NewError("INVALID_REQUEST", "The source open reads no point.")
	}
	if err := ValidateCatalog(catalog); err != nil {
		return ResourceType{}, err
	}
	target := request.Target
	get := operationTarget{
		route: target.Route, provider: target.Provider, typ: target.Type, representation: target.Representation,
		scope: target.Scope, address: request.Point, operation: OperationGet,
	}
	descriptor, _, err := admitTarget(catalog, get)
	if ErrorCode(err) == errorCodeUnsupported {
		return ResourceType{}, pointReadUnsupported()
	}
	if err != nil {
		return ResourceType{}, err
	}
	if request.Mode == SourceModeSnapshotAndUpdates {
		updates := get
		updates.address, updates.operation = nil, OperationSourceUpdates
		if _, _, err = admitTarget(catalog, updates); err != nil {
			return ResourceType{}, err
		}
	}
	if err = checkPointRead(request, descriptor); err != nil {
		return ResourceType{}, err
	}
	return descriptor, nil
}

func pointReadUnsupported() error {
	return NewError(errorCodeUnsupported, "A point read needs a read by ID.")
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

// PointObservations returns the observations of the record at point, on a slice
// of their own when any other is dropped; observations is never modified. A
// transport holds a point read with it whatever implements the source.
func PointObservations(point ResourceAddress, observations []SourceObservation) []SourceObservation {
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

// PointChanges returns the changes of the record at point, on a slice of their
// own when any other is dropped; changes is never modified. A change without the
// member that names its record is kept, for validation to refuse.
func PointChanges(point ResourceAddress, changes []SourceChange) []SourceChange {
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
