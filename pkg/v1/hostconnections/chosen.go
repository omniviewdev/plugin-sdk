package hostconnections

import (
	"context"
	"fmt"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

const chosenGone = "What was chosen is gone, or another object has its name. Open it again."

// Chosen reads an object a person chose, of owner's connection: the one its reference names, and no other of its
// address. Where it is gone, or another has its name (another incarnation), the answer is CONFLICT. A planner takes the
// record's SourceRevision as the revision of its target: a record that has none cannot be written by a plan.
func Chosen(
	ctx context.Context, client Client, owner string, route resourcev2.AccessRoute, reference resourcev2.ResourceReference,
) (resourcev2.Record, error) {
	var none resourcev2.Record
	if reference.Incarnation == nil {
		return none, resourcev2.NewError("INVALID_REQUEST", "A chosen object is named with its incarnation.")
	}
	catalog, err := client.Catalog(ctx, owner, resourcev2.CatalogRequest{Route: route})
	if err != nil {
		return none, err
	}
	for i := range catalog.Types {
		typ := &catalog.Types[i]
		if typ.Type != reference.Address.Type {
			continue
		}
		scope := make(resourcev2.QueryScope, 0, len(typ.QueryDimensions))
		for _, dimension := range typ.QueryDimensions {
			scope = append(scope, resourcev2.ScopeConstraint{Dimension: dimension.Name, Match: resourcev2.ScopeAny})
		}
		target, resolveErr := client.ResolveTarget(ctx, owner, ResolveTargetRequest{
			Route: route, Type: typ.Type, Scope: scope, Representation: typ.DefaultRepresentation,
		})
		if resolveErr != nil {
			return none, resolveErr
		}
		// By address alone: an owner answers a read that names another incarnation in its own words, and what is there
		// now is compared here.
		record, getErr := client.Get(ctx, owner, target.TargetID, resourcev2.GetRequest{
			Route: route, Reference: resourcev2.ResourceReference{Address: reference.Address},
			Representation: target.Target.Representation,
		})
		switch {
		case resourcev2.ErrorCode(getErr) == "NOT_FOUND":
			return none, resourcev2.NewError("CONFLICT", chosenGone)
		case getErr != nil:
			return none, getErr
		case record.Reference.Incarnation == nil || *record.Reference.Incarnation != *reference.Incarnation:
			return none, resourcev2.NewError("CONFLICT", chosenGone)
		}
		return record, nil
	}
	return none, resourcev2.NewError(
		"UNSUPPORTED", fmt.Sprintf("This connection does not list %s.", reference.Address.Type),
	)
}

// Field is the value at path of a record's body, through its maps, and whether it is there.
func Field(record resourcev2.Record, path ...string) (resourcev2.Value, bool) {
	value := record.Body
	for _, name := range path {
		member, ok := value.Map[name]
		if !ok {
			return resourcev2.Value{}, false
		}
		value = member
	}
	return value, true
}
