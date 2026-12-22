// Package resourcetest holds what a provider of resource v2 runs its own code against.
//
// ApplyPatch is the reference applier of a field patch (resourcev2.FieldChange documents the meaning), and
// CheckPatchHandler runs a provider's patch function against the cases that fix that meaning, so a provider's
// MutatePatch and the reference cannot drift apart on a place that is absent, a parent that is not a map, or an
// expectation of absence.
package resourcetest

import (
	"slices"
	"time"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

const (
	kindMap  = "map"
	kindList = "list"
	kindTime = "timestamp"

	// conflictSentence is the public sentence of every place of a conflict: it names no value.
	conflictSentence = "The value changed since it was read."
	// referenceName names the connection and the object of the request that carries a patch to be checked.
	referenceName = "reference"
)

// ApplyPatch is the reference applier of a field patch to the body of a stored object, which is a map. It returns
// the patched body and leaves body as it was: the patch is checked against body first, and then applied to a
// copy, all or none. A patch that is not valid (see resourcev2.ValidateMutationRequest) is INVALID_REQUEST. A
// failed expectation, and a parent that exists and is not a map, make a CONFLICT whose Fields name the place of
// every such change (resourcev2.ConflictFields).
func ApplyPatch(body resourcev2.Value, patch []resourcev2.FieldChange) (resourcev2.Value, error) {
	if body.Kind != kindMap {
		return resourcev2.Value{}, resourcev2.NewError("INVALID_REQUEST", "The object is not a map.")
	}
	if err := resourcev2.ValidateMutationRequest(patchRequest(patch)); err != nil {
		return resourcev2.Value{}, err
	}
	var conflicts []resourcev2.FieldPath
	for i := range patch {
		if !holds(body, &patch[i]) {
			conflicts = append(conflicts, patch[i].Path)
		}
	}
	if len(conflicts) != 0 {
		return resourcev2.Value{}, &resourcev2.ResourceOperationError{
			Code: "CONFLICT", Message: "The object changed.",
			Fields: resourcev2.ConflictFields(conflictSentence, conflicts...),
		}
	}
	out := clone(body)
	for i := range patch {
		change := &patch[i]
		if change.Remove {
			remove(&out, change.Path)
		} else {
			set(&out, change.Path, *change.Value)
		}
	}
	return out, nil
}

// patchRequest wraps a patch in the request that carries it, to hold it to the rules of one.
func patchRequest(patch []resourcev2.FieldChange) resourcev2.MutationRequest {
	return resourcev2.MutationRequest{
		Route: resourcev2.AccessRoute{Connection: referenceName},
		Reference: resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
			Provider: referenceName, Authority: referenceName, Type: referenceName, ID: referenceName,
			Scope: []resourcev2.ScopeEntry{},
		}},
		Operation: "update",
		Patch:     patch,
	}
}

// holds reports whether a change can be applied to body: no parent of its place exists and is not a map, and its
// expectation, if it states one, holds.
func holds(body resourcev2.Value, change *resourcev2.FieldChange) bool {
	current, found, parentOK := lookup(body, change.Path)
	switch {
	case !parentOK:
		return false
	case change.ExpectAbsent:
		return !found
	case change.Expected != nil:
		return found && equal(current, *change.Expected)
	}
	return true
}

// lookup finds the place of path in body. parentOK is false when a parent of the place exists and is not a map.
func lookup(body resourcev2.Value, path resourcev2.FieldPath) (resourcev2.Value, bool, bool) {
	current := body
	for i, key := range path {
		if current.Kind != kindMap {
			return resourcev2.Value{}, false, false
		}
		next, ok := current.Map[key]
		if !ok {
			return resourcev2.Value{}, false, true
		}
		if i == len(path)-1 {
			return next, true, true
		}
		current = next
	}
	return current, true, true
}

// set sets the place of path in root, a map, and creates the parent maps it lacks.
func set(root *resourcev2.Value, path resourcev2.FieldPath, value resourcev2.Value) {
	if root.Map == nil {
		root.Map = map[string]resourcev2.Value{}
	}
	members := root.Map
	for _, key := range path[:len(path)-1] {
		next, ok := members[key]
		if !ok {
			next = resourcev2.Value{Kind: kindMap, Map: map[string]resourcev2.Value{}}
			members[key] = next
		}
		members = next.Map
	}
	members[path[len(path)-1]] = clone(value)
}

// remove removes the place of path in root. A place that is absent stays absent.
func remove(root *resourcev2.Value, path resourcev2.FieldPath) {
	members := root.Map
	for _, key := range path[:len(path)-1] {
		next, ok := members[key]
		if !ok {
			return
		}
		members = next.Map
	}
	delete(members, path[len(path)-1])
}

// clone returns a copy of v that shares no map or list with it.
func clone(v resourcev2.Value) resourcev2.Value {
	switch v.Kind {
	case kindList:
		out := v
		out.List = make([]resourcev2.Value, len(v.List))
		for i := range v.List {
			out.List[i] = clone(v.List[i])
		}
		return out
	case kindMap:
		out := v
		out.Map = make(map[string]resourcev2.Value, len(v.Map))
		for key, member := range v.Map {
			out.Map[key] = clone(member)
		}
		return out
	}
	return v
}

// sameInstant reports whether two RFC 3339 timestamps name one instant, whatever their offsets. A timestamp that does
// not parse is equal only to the same text.
func sameInstant(a, b string) bool {
	ta, errA := time.Parse(time.RFC3339Nano, a)
	tb, errB := time.Parse(time.RFC3339Nano, b)
	if errA != nil || errB != nil {
		return a == b
	}
	return ta.Equal(tb)
}

// equal reports whether a and b are the same value of the same kind. An int64 and a double of one number are not
// equal, a list is equal when every member is, in order, a map when it holds the same keys with equal members (key
// order is no part of a map), and a timestamp when it names the same instant.
func equal(a, b resourcev2.Value) bool {
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case "bool":
		return a.Bool == b.Bool
	case "string":
		return a.String == b.String
	case "int64":
		return a.Int == b.Int
	case "uint64":
		return a.Uint == b.Uint
	case "double":
		return a.Double == b.Double
	case kindTime:
		return sameInstant(a.Timestamp, b.Timestamp)
	case kindList:
		return slices.EqualFunc(a.List, b.List, equal)
	case kindMap:
		if len(a.Map) != len(b.Map) {
			return false
		}
		for key, member := range a.Map {
			other, ok := b.Map[key]
			if !ok || !equal(member, other) {
				return false
			}
		}
	}
	return true
}
