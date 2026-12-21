package plugin

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"
	"google.golang.org/protobuf/types/descriptorpb"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

const (
	// capabilityDryRunField is Capability.dry_run on the wire.
	capabilityDryRunField int32 = 4
	// mutationDryRunField is MutationInput.dry_run on the wire.
	mutationDryRunField int32 = 6
)

// beforeDryRun is the schema of SDK v0.58.0, the last release before mutation dry runs: the current domain
// schema without Capability.dry_run and MutationInput.dry_run, rebuilt in a private registry so it can live
// beside the current one under the same names. Its strict decoder refuses a field it does not know. It returns
// the Request and Response messages.
func beforeDryRun(t *testing.T) (protoreflect.MessageDescriptor, protoreflect.MessageDescriptor) {
	t.Helper()
	fdp := protodesc.ToFileDescriptorProto(resourcepb.File_proto_resource_v2_domain_proto)
	removed := map[string]int32{"Capability": capabilityDryRunField, "MutationInput": mutationDryRunField}
	for _, message := range fdp.GetMessageType() {
		number, ok := removed[message.GetName()]
		if !ok {
			continue
		}
		before := len(message.GetField())
		message.Field = slices.DeleteFunc(message.GetField(), func(field *descriptorpb.FieldDescriptorProto) bool {
			return field.GetNumber() == number
		})
		if len(message.GetField()) != before-1 {
			t.Fatalf("%s has no field %d to remove", message.GetName(), number)
		}
		delete(removed, message.GetName())
	}
	if len(removed) != 0 {
		t.Fatalf("the schema before dry runs still has %v", removed)
	}
	file, err := protodesc.NewFile(fdp, new(protoregistry.Files))
	if err != nil {
		t.Fatal(err)
	}
	return file.Messages().ByName("Request"), file.Messages().ByName("Response")
}

// A host built on SDK v0.58.0 rejects any field it does not know, and one that fails to validate a plugin's
// catalog does not start the plugin. Whatever the plugin declares, such a host is sent a catalog it admits.
func TestAHostThatPredatesMutationDryRunAdmitsWhatAPluginSends(t *testing.T) {
	_, old := beforeDryRun(t)
	s := &server{impl: dryRunPlugin(t, &dryRunPluginCalls{}, updateCapability(true))}
	admit := func(announced ...string) error {
		out, err := s.Call(announcing(announced...), environmentCatalogRequest())
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := proto.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		return ValidateWire(encoded, old)
	}
	if err := admit("mutationDryRun"); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("the old reader no longer refuses the flag, so this proves nothing: %v", err)
	}
	for _, announced := range [][]string{nil, {v058Announces}} {
		if err := admit(announced...); err != nil {
			t.Fatalf("a host built before mutation dry runs refuses the catalog it is sent (announced %v): %v", announced, err)
		}
	}
}

// A plugin built on SDK v0.58.0 admits every update a host built on this SDK sends without a dry run, and
// refuses one that carries it: it does not ignore the field. The permissive legacy writer of the fixture above
// is the worst case this SDK still guards against, a plugin that reads the wire loosely.
func TestAPluginThatPredatesMutationDryRunAdmitsAnOrdinaryUpdateAndRefusesADryRun(t *testing.T) {
	old, _ := beforeDryRun(t)
	encode := func(dryRun bool) []byte {
		input, err := resourcev2.ToProtoMutationRequest(dryRunRequest(dryRun))
		if err != nil {
			t.Fatal(err)
		}
		encoded, err := proto.Marshal(&resourcepb.Request{
			Version: contract.ResourceWire, Operation: &resourcepb.Request_Mutate{Mutate: input},
		})
		if err != nil {
			t.Fatal(err)
		}
		return encoded
	}
	if err := ValidateWire(encode(false), old); err != nil {
		t.Fatalf("a plugin built before mutation dry runs refuses an ordinary update: %v", err)
	}
	if err := ValidateWire(encode(true), old); resourcev2.ErrorCode(err) != "UNSUPPORTED" {
		t.Fatalf("a plugin built before mutation dry runs admits a dry run: %v", err)
	}
}

// dryRunSnapshotProvider serves one immutable catalog that declares a dry run, and states the trait while stated is
// set: the provider's own trait list, which a plugin may change between two calls.
type dryRunSnapshotProvider struct {
	snapshotProvider

	stated atomic.Bool
}

func (p *dryRunSnapshotProvider) Features(context.Context) (resourcev2.FeatureSet, error) {
	traits := []resourcev2.Feature{}
	if p.stated.Load() {
		traits = append(traits, resourcev2.FeatureMutationDryRun)
	}
	return resourcev2.FeatureSet{Traits: traits}, nil
}

func (p *dryRunSnapshotProvider) Mutate(context.Context, resourcev2.MutationRequest) (resourcev2.Record, error) {
	return resourcev2.Record{}, resourcev2.NewError("INTERNAL", "not called")
}

func (p *dryRunSnapshotProvider) MutateDryRun(context.Context, resourcev2.MutationRequest) (resourcev2.Record, error) {
	return resourcev2.Record{}, resourcev2.NewError("INTERNAL", "not called")
}

// A confirmed catalog is the catalog the plugin validated against its traits then. The same catalog pointer is
// not confirmed again once the plugin no longer states the trait its flag needs: it is validated, and refused.
func TestACatalogConfirmationHoldsOnlyWhileTheProviderStatesMutationDryRun(t *testing.T) {
	p := &dryRunSnapshotProvider{}
	p.stated.Store(true)
	catalog := dryRunCatalog(updateCapability(true))
	p.current.Store(&catalog)
	var size atomic.Int64
	client, _ := snapshotClient(t, p, &size)
	in := resourcev2.CatalogRequest{Route: resourcev2.AccessRoute{Connection: "one"}}

	if _, err := client.Catalog(t.Context(), in); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Catalog(t.Context(), in); err != nil || size.Load() > 2 {
		t.Fatalf("the unchanged catalog was not confirmed: %v, %d bytes", err, size.Load())
	}
	p.stated.Store(false) // The same catalog pointer, a provider that withdrew the trait.
	if _, err := client.Catalog(t.Context(), in); resourcev2.ErrorCode(err) != "INVALID_REQUEST" {
		t.Fatalf("a flagged catalog was confirmed without the trait: %v", err)
	}
	p.stated.Store(true)
	if _, err := client.Catalog(t.Context(), in); err != nil {
		t.Fatalf("the catalog was refused once the trait was stated again: %v", err)
	}
}
