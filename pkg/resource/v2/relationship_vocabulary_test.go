package resourcev2_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/proto"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

const invalidRequest = "INVALID_REQUEST"

func descriptorOf(
	relationship resourcev2.RelationshipType,
	direction resourcev2.EdgeDirection,
) resourcev2.RelationshipDescriptor {
	return resourcev2.RelationshipDescriptor{
		Type:            relationship,
		TargetType:      "opaque/target",
		Label:           "label",
		Direction:       direction,
		TargetScope:     []resourcev2.ScopeEntry{},
		ScopeExtractors: []resourcev2.ScopeExtractor{},
	}
}

func roundTripDescriptor(
	t *testing.T,
	descriptor resourcev2.RelationshipDescriptor,
) (resourcev2.RelationshipDescriptor, error) {
	t.Helper()
	encoded, err := resourcev2.ToProtoRelationshipDescriptor(descriptor)
	if err != nil {
		return resourcev2.RelationshipDescriptor{}, err
	}
	data, err := proto.Marshal(encoded)
	require.NoError(t, err)
	var decoded resourcepb.RelationshipDescriptor
	require.NoError(t, proto.Unmarshal(data, &decoded))
	return resourcev2.FromProtoRelationshipDescriptor(&decoded)
}

// The seven core types of the first vocabulary and the four added to it, each named as a peer writes it on the wire.
func TestEveryCoreRelationshipValidatesWithItsHolderDirection(t *testing.T) {
	for _, tc := range []struct {
		name      string
		holder    resourcev2.EdgeDirection
		symmetric bool
	}{
		{"owns", resourcev2.EdgeIncoming, false},
		{"runs_on", resourcev2.EdgeOutgoing, false},
		{"uses", resourcev2.EdgeOutgoing, false},
		{"exposes", resourcev2.EdgeOutgoing, false},
		{"manages", resourcev2.EdgeOutgoing, false},
		{"member_of", resourcev2.EdgeOutgoing, false},
		{"selects", resourcev2.EdgeOutgoing, false},
		{"same_resource", resourcev2.EdgeSymmetric, true},
		{"backed_by", resourcev2.EdgeOutgoing, false},
		{"authenticates_with", resourcev2.EdgeOutgoing, false},
		{"issued_by", resourcev2.EdgeOutgoing, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			relationship := resourcev2.RelationshipType(tc.name)
			require.True(t, relationship.Core())
			require.True(t, relationship.Valid())
			require.Equal(t, tc.symmetric, relationship.Symmetric())

			holder, core := relationship.HolderDirection()
			require.True(t, core)
			require.Equal(t, tc.holder, holder)

			descriptor := descriptorOf(relationship, holder)
			require.True(t, descriptor.HeldBySource())
			decoded, err := roundTripDescriptor(t, descriptor)
			require.NoError(t, err)
			require.Equal(t, descriptor, decoded)

			if tc.symmetric {
				return
			}
			// The other end of a relationship does not record it, so a descriptor that says so is not held by its source.
			opposite := resourcev2.EdgeIncoming
			if holder == resourcev2.EdgeIncoming {
				opposite = resourcev2.EdgeOutgoing
			}
			notHeld := descriptorOf(relationship, opposite)
			require.False(t, notHeld.HeldBySource())
			_, err = roundTripDescriptor(t, notHeld)
			require.NoError(t, err, "the other direction is a valid declaration that the source does not record")
		})
	}
}

func TestOnlySameResourceIsSymmetric(t *testing.T) {
	for _, tc := range []struct {
		name         string
		relationship resourcev2.RelationshipType
		direction    resourcev2.EdgeDirection
		valid        bool
	}{
		{"same_resource symmetric", "same_resource", resourcev2.EdgeSymmetric, true},
		{"same_resource outgoing", "same_resource", resourcev2.EdgeOutgoing, false},
		{"same_resource incoming", "same_resource", resourcev2.EdgeIncoming, false},
		{"a core type symmetric", "uses", resourcev2.EdgeSymmetric, false},
		{"owns symmetric", "owns", resourcev2.EdgeSymmetric, false},
		{"a plugin relation symmetric", "kubernetes.routes_to", resourcev2.EdgeSymmetric, false},
		{"an unknown direction", "uses", resourcev2.EdgeDirection("sideways"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := roundTripDescriptor(t, descriptorOf(tc.relationship, tc.direction))
			if tc.valid {
				require.NoError(t, err)
				return
			}
			require.Equal(t, invalidRequest, resourcev2.ErrorCode(err), "%v", err)
		})
	}
}

func TestPluginRelationForm(t *testing.T) {
	for name, want := range map[string]bool{
		"kubernetes.routes_to":     true,
		"aws.ec2_instance":         true,
		"s3.bucket2":               true,
		"activity-monitor.watches": true,
		"a.b":                      true,
		"kubernetes.owns":          true,
		"kubernetes":               false,
		"":                         false,
		".owns":                    false,
		"kubernetes.":              false,
		"Kubernetes.owns":          false,
		"kubernetes.Owns":          false,
		"kubernetes.routes.to":     false,
		"kubernetes..owns":         false,
		"kube netes.owns":          false,
		"1kube.owns":               false,
		"kubernetes.2owns":         false,
		"kubernetes._owns":         false,
		"kubernetes.owns_":         false,
		"kubernetes.runs__on":      false,
		"kubernetes.runs_-on":      false,
		"-kubernetes.owns":         false,
		"kubernetes-.owns":         false,
		"kubernetes.né":            false,
		"controller":               false,
		"member":                   false,
		"Owns":                     false,
		"runs-on":                  false,
	} {
		require.Equal(t, want, resourcev2.RelationshipType(name).Valid(), "%q", name)
	}

	plugin := "kubernetes."
	atLimit := plugin + strings.Repeat("a", resourcev2.MaxRelationshipTypeBytes-len(plugin))
	require.Len(t, atLimit, resourcev2.MaxRelationshipTypeBytes)
	require.True(t, resourcev2.RelationshipType(atLimit).Valid())
	require.False(t, resourcev2.RelationshipType(atLimit+"a").Valid())
}

func TestPluginRelationIsHeldBySourceInEveryDirection(t *testing.T) {
	for _, direction := range []resourcev2.EdgeDirection{resourcev2.EdgeOutgoing, resourcev2.EdgeIncoming} {
		descriptor := descriptorOf("kubernetes.routes_to", direction)
		_, core := descriptor.Type.HolderDirection()
		require.False(t, core, "a plugin relation has no entry in the table of core relationships")
		require.True(t, descriptor.HeldBySource())
	}
}

func TestRelationshipCatalogAgreesOnOneDirectionPerPluginRelation(t *testing.T) {
	routes := func(direction resourcev2.EdgeDirection) resourcev2.RelationshipDescriptor {
		return descriptorOf("kubernetes.routes_to", direction)
	}
	for _, tc := range []struct {
		name        string
		descriptors map[string][]resourcev2.RelationshipDescriptor
		valid       bool
	}{
		{"none", nil, true},
		{
			"one direction in two types",
			map[string][]resourcev2.RelationshipDescriptor{
				"k8s:/ingresses": {routes(resourcev2.EdgeIncoming)}, "k8s:/gateways": {routes(resourcev2.EdgeIncoming)},
			},
			true,
		},
		{
			"two directions in two types",
			map[string][]resourcev2.RelationshipDescriptor{
				"k8s:/ingresses": {routes(resourcev2.EdgeOutgoing)}, "k8s:/gateways": {routes(resourcev2.EdgeIncoming)},
			},
			false,
		},
		{
			"two directions in one type",
			map[string][]resourcev2.RelationshipDescriptor{
				"k8s:/ingresses": {routes(resourcev2.EdgeOutgoing), routes(resourcev2.EdgeIncoming)},
			},
			false,
		},
		{
			"a core relationship says both ends",
			map[string][]resourcev2.RelationshipDescriptor{
				"k8s:/pods":        {descriptorOf(resourcev2.RelOwns, resourcev2.EdgeIncoming)},
				"k8s:/replicasets": {descriptorOf(resourcev2.RelOwns, resourcev2.EdgeOutgoing)},
			},
			true,
		},
		{
			"a descriptor that is not valid",
			map[string][]resourcev2.RelationshipDescriptor{"k8s:/pods": {descriptorOf("controller", resourcev2.EdgeOutgoing)}},
			false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := resourcev2.ValidateRelationshipCatalog(tc.descriptors)
			if tc.valid {
				require.NoError(t, err)
				return
			}
			require.Equal(t, invalidRequest, resourcev2.ErrorCode(err), "%v", err)
		})
	}

	err := resourcev2.ValidateRelationshipCatalog(map[string][]resourcev2.RelationshipDescriptor{
		"a": {routes(resourcev2.EdgeOutgoing)}, "b": {routes(resourcev2.EdgeIncoming)},
	})
	require.ErrorContains(t, err, "kubernetes.routes_to")
}

func TestExtractorMethodIsClosed(t *testing.T) {
	extractorOf := func(method string) resourcev2.RelationshipDescriptor {
		descriptor := descriptorOf(resourcev2.RelSelects, resourcev2.EdgeOutgoing)
		descriptor.Extractor = &resourcev2.RelationshipExtractor{
			Method: resourcev2.ExtractorMethod(method), FieldPath: "spec.selector",
		}
		return descriptor
	}
	for _, method := range []string{"fieldPath", "labelSelector", "labelSelectorObject"} {
		decoded, err := roundTripDescriptor(t, extractorOf(method))
		require.NoError(t, err, method)
		require.Equal(t, resourcev2.ExtractorMethod(method), decoded.Extractor.Method)
		require.True(t, decoded.Extractor.Method.Valid())
	}
	for _, method := range []string{"", "regex", "fieldpath", "FieldPath", "label_selector", "fieldPath "} {
		_, err := roundTripDescriptor(t, extractorOf(method))
		require.Equal(t, invalidRequest, resourcev2.ErrorCode(err), "%q: %v", method, err)
	}

	// A peer that writes the method itself is refused at decode, as one that sends an unknown field is.
	encoded, err := resourcev2.ToProtoRelationshipDescriptor(extractorOf("fieldPath"))
	require.NoError(t, err)
	encoded.ExtractorJson = []byte(`{"method":"xpath","fieldPath":"spec.selector"}`)
	_, err = resourcev2.FromProtoRelationshipDescriptor(encoded)
	require.Equal(t, invalidRequest, resourcev2.ErrorCode(err), "%v", err)
}

func linkTarget() resourcev2.ResourceReference {
	return resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
		Provider: "test", Authority: "authority", Type: "opaque/type", Scope: []resourcev2.ScopeEntry{}, ID: "owner",
	}}
}

func observationWithLinks(links ...resourcev2.DerivedLink) resourcev2.SourceObservation {
	return resourcev2.SourceObservation{
		Record: resourcev2.CompactSourceRecord(resourcev2.Record{
			Reference:      resourcev2.ResourceReference{Address: linkTarget().Address},
			Body:           resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{}},
			Representation: resourcev2.Representation{ID: "document", Revision: "1"},
			Coverage:       resourcev2.Coverage{Kind: "complete", Paths: []string{}},
		}),
		Derived: &resourcev2.DerivedFacts{Links: links},
	}
}

func decodeObservation(t *testing.T, encoded *resourcepb.SourceObservation) resourcev2.SourceObservation {
	t.Helper()
	data, err := proto.Marshal(encoded)
	require.NoError(t, err)
	var wire resourcepb.SourceObservation
	require.NoError(t, proto.Unmarshal(data, &wire))
	decoded, err := resourcev2.FromProtoSourceObservation(&wire)
	require.NoError(t, err)
	return decoded
}

func TestDerivedLinkDirectionRoundTrips(t *testing.T) {
	links := []resourcev2.DerivedLink{
		{Relation: resourcev2.LinkRelationOwns, Direction: resourcev2.EdgeIncoming, Target: linkTarget(), UID: "owner-uid"},
		{Relation: resourcev2.LinkRelationMemberOf, Direction: resourcev2.EdgeOutgoing, Target: linkTarget()},
		{Relation: "same_resource", Direction: resourcev2.EdgeSymmetric, Target: linkTarget()},
		{Relation: "kubernetes.routes_to", Direction: resourcev2.EdgeIncoming, Target: linkTarget()},
	}
	observation := observationWithLinks(links...)
	encoded, err := resourcev2.ToProtoSourceObservation(observation)
	require.NoError(t, err)

	decoded := decodeObservation(t, encoded)
	require.NotNil(t, decoded.Derived)
	require.Equal(t, links, decoded.Derived.Links)

	// JSON carries the direction too, and leaves the outgoing one implicit.
	data, err := json.Marshal(observation)
	require.NoError(t, err)
	var fromJSON resourcev2.SourceObservation
	require.NoError(t, json.Unmarshal(data, &fromJSON))
	require.Equal(t, links, fromJSON.Derived.Links)
}

func TestDerivedLinkRelationMustBeInTheVocabulary(t *testing.T) {
	// The two names the vocabulary replaced, and text that is neither core nor <plugin>.<name>.
	for _, relation := range []string{"controller", "member", "Owns", "owner", "kubernetes", "kubernetes.owns.owns", ""} {
		t.Run(relation, func(t *testing.T) {
			link := resourcev2.DerivedLink{Relation: relation, Target: linkTarget()}
			_, err := resourcev2.ToProtoSourceObservation(observationWithLinks(link))
			require.Equal(t, invalidRequest, resourcev2.ErrorCode(err), "encode: %v", err)

			// A peer that sends one anyway loses the facts and keeps the observation: the SDK never fails a record on them.
			valid, err := resourcev2.ToProtoSourceObservation(observationWithLinks(
				resourcev2.DerivedLink{Relation: "owns", Direction: resourcev2.EdgeIncoming, Target: linkTarget()},
			))
			require.NoError(t, err)
			valid.Derived.Links[0].Relation = relation
			decoded := decodeObservation(t, valid)
			require.Nil(t, decoded.Derived, "decode")
			require.Equal(t, linkTarget().Address, decoded.Record.Reference.Address, "the observation is kept")
		})
	}

	// A type may declare only relations of the vocabulary, in a catalog written or read.
	for _, relation := range []string{"controller", "member", "Owns"} {
		resourceType := resourcev2.ResourceType{
			Type: "opaque/type", IdentityDimensions: []resourcev2.Dimension{}, QueryDimensions: []resourcev2.Dimension{},
			Representations: []resourcev2.Representation{{ID: "document", Revision: "1"}},
			Capabilities:    []resourcev2.Capability{}, Links: []string{relation},
		}
		catalog := resourcev2.Catalog{
			Provider: "test", Revision: "1", Coverage: resourcev2.Coverage{Kind: "complete", Paths: []string{}},
			Types: []resourcev2.ResourceType{resourceType},
		}
		_, err := resourcev2.ToProtoCatalog(catalog)
		require.Equal(t, invalidRequest, resourcev2.ErrorCode(err), "encode %q: %v", relation, err)

		resourceType.Links = []string{"owns"}
		catalog.Types = []resourcev2.ResourceType{resourceType}
		encoded, err := resourcev2.ToProtoCatalog(catalog)
		require.NoError(t, err)
		encoded.Types[0].Links = []string{relation}
		_, err = resourcev2.FromProtoCatalog(encoded)
		require.Equal(t, invalidRequest, resourcev2.ErrorCode(err), "decode %q: %v", relation, err)
	}
}

func TestDerivedLinkDirectionMustFitItsRelation(t *testing.T) {
	for name, link := range map[string]resourcev2.DerivedLink{
		"symmetric on a directed relation":    {Relation: "owns", Direction: resourcev2.EdgeSymmetric},
		"outgoing on same_resource":           {Relation: "same_resource", Direction: resourcev2.EdgeOutgoing},
		"incoming on same_resource":           {Relation: "same_resource", Direction: resourcev2.EdgeIncoming},
		"symmetric on a plugin relation":      {Relation: "kubernetes.routes_to", Direction: resourcev2.EdgeSymmetric},
		"a direction that is not one of them": {Relation: "owns", Direction: resourcev2.EdgeDirection("up")},
	} {
		t.Run(name, func(t *testing.T) {
			link.Target = linkTarget()
			_, err := resourcev2.ToProtoSourceObservation(observationWithLinks(link))
			require.Equal(t, invalidRequest, resourcev2.ErrorCode(err), "encode: %v", err)

			valid, err := resourcev2.ToProtoSourceObservation(observationWithLinks(
				resourcev2.DerivedLink{Relation: "owns", Direction: resourcev2.EdgeIncoming, Target: linkTarget()},
			))
			require.NoError(t, err)
			valid.Derived.Links[0].Relation, valid.Derived.Links[0].Direction = link.Relation, string(link.Direction)
			require.Nil(t, decodeObservation(t, valid).Derived, "decode")
		})
	}
}
