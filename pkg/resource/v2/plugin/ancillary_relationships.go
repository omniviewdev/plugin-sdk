package plugin

import (
	"context"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// relationshipHealthCall keeps relationship, health, and event response checks local.
// The shared ancillaryCallHandler owns admission and response validation.
func (s *ancillaryServer) relationshipHealthCall(
	ctx context.Context,
	r *resourcepb.AncillaryRequest,
	route resourcev2.AccessRoute,
) (*resourcepb.AncillaryResponse, error) {
	switch r.Operation {
	case ancillaryRelationships:
		return s.relationshipCatalog(ctx, r, route)
	case ancillaryHealth, ancillaryEvents:
		return s.resourceHealthEvents(ctx, r)
	default:
		return nil, unsupported("unknown ancillary operation")
	}
}

func (s *ancillaryServer) relationshipCatalog(
	ctx context.Context,
	r *resourcepb.AncillaryRequest,
	route resourcev2.AccessRoute,
) (*resourcepb.AncillaryResponse, error) {
	impl := s.owner.impl
	out := &resourcepb.AncillaryResponse{Version: contract.ResourceWire}
	if route.Connection == "" || r.Type == "" {
		return nil, invalid("missing relationship target")
	}
	p, ok := impl.(resourcev2.RelationshipProvider)
	if !ok {
		return nil, unsupported("relationships unsupported")
	}
	v, err := p.GetRelationships(ctx, route, r.Type)
	if err != nil {
		return nil, err
	}
	result := &resourcepb.RelationshipDescriptors{}
	for i := range v {
		p, err := resourcev2.ToProtoRelationshipDescriptor(v[i])
		if err != nil {
			return nil, err
		}
		result.Descriptors = append(result.Descriptors, p)
	}
	out.Result = &resourcepb.AncillaryResponse_Relationships{Relationships: result}
	return out, nil
}

func (s *ancillaryServer) resourceHealthEvents(
	ctx context.Context,
	r *resourcepb.AncillaryRequest,
) (*resourcepb.AncillaryResponse, error) {
	in, err := resourcev2.FromProtoGetRequest(r.Get)
	if err != nil {
		return nil, err
	}
	if r.Operation == ancillaryHealth {
		return s.resourceHealth(ctx, r, in)
	}
	return s.resourceEvents(ctx, r, in)
}

func (s *ancillaryServer) resourceHealth(
	ctx context.Context,
	r *resourcepb.AncillaryRequest,
	in resourcev2.GetRequest,
) (*resourcepb.AncillaryResponse, error) {
	impl := s.owner.impl
	out := &resourcepb.AncillaryResponse{Version: contract.ResourceWire}
	p, ok := impl.(resourcev2.HealthProvider)
	if !ok {
		return nil, unsupported("health unsupported")
	}
	body, err := resourcev2.FromProtoValue(r.Value)
	if err != nil {
		return nil, err
	}
	v, err := p.GetHealth(ctx, in, body)
	if err != nil {
		return nil, err
	}
	result := &resourcepb.OptionalHealth{}
	if v != nil {
		result.Health, err = resourcev2.ToProtoResourceHealth(*v)
		if err != nil {
			return nil, err
		}
	}
	out.Result = &resourcepb.AncillaryResponse_Health{Health: result}
	return out, nil
}

func (s *ancillaryServer) resourceEvents(
	ctx context.Context,
	r *resourcepb.AncillaryRequest,
	in resourcev2.GetRequest,
) (*resourcepb.AncillaryResponse, error) {
	impl := s.owner.impl
	out := &resourcepb.AncillaryResponse{Version: contract.ResourceWire}
	if r.Limit > MaxPageSize {
		return nil, limited("event limit exceeds bound")
	}
	p, ok := impl.(resourcev2.HealthProvider)
	if !ok {
		return nil, unsupported("health unsupported")
	}
	v, err := p.GetResourceEvents(ctx, in, r.Limit)
	if err != nil {
		return nil, err
	}
	if len(v) > MaxPageSize || r.Limit > 0 && len(v) > int(r.Limit) {
		return nil, limited("event count exceeds bound")
	}
	result := &resourcepb.ResourceEvents{}
	for i := range v {
		p, err := resourcev2.ToProtoResourceEvent(v[i])
		if err != nil {
			return nil, err
		}
		result.Events = append(result.Events, p)
	}
	out.Result = &resourcepb.AncillaryResponse_Events{Events: result}
	return out, nil
}
