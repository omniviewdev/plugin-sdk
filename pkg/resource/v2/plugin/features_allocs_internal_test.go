package plugin

import (
	"context"
	"testing"

	"google.golang.org/grpc/metadata"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// Every call asks for a dozen traits, so asking for one must not cost a copy of the metadata of the call.
func TestAskingForATraitDoesNotCopyTheMetadata(t *testing.T) {
	md := metadata.Pairs(featureExtensionsMetadata, string(resourcev2.FeaturePointReads))
	for _, key := range []string{
		":authority", "content-type", "user-agent", "grpc-accept-encoding", "traceparent", "x-one", "x-two", "x-three",
	} {
		md.Append(key, "value")
	}
	ctx := metadata.NewIncomingContext(context.Background(), md)
	var announced bool
	allocations := testing.AllocsPerRun(100, func() { announced = announcesFeature(ctx, resourcev2.FeaturePointReads) })
	if !announced {
		t.Fatal("the announced trait was not read")
	}
	if allocations > 8 {
		t.Fatalf("asking for one trait allocated %.0f times", allocations)
	}
}
