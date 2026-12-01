package plugin

import (
	"context"
	"slices"
	"strings"

	"google.golang.org/grpc/metadata"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// extensionFeatures are the traits introduced after hosts began to refuse a trait
// they do not know: ValidateFeatures reports one as UNSUPPORTED, and a host that
// cannot validate what a plugin advertises does not start the plugin. A plugin
// states an extension trait only to a host that announced it in the metadata of
// its Features call, so a host built before the trait is told what it always was
// and the trait cannot cost it the plugin. Add a trait here when it is introduced.
var extensionFeatures = []resourcev2.Feature{resourcev2.FeatureScopeValuesWatch}

const (
	featureExtensionsMetadata = "omniview-resource-feature-extensions"
	maxFeatureExtensionsBytes = 1024
)

// Features negotiates optional remote traits independently of Client's method set.
func (c *Client) Features(ctx context.Context) (resourcev2.FeatureSet, error) {
	if err := ctx.Err(); err != nil {
		return resourcev2.FeatureSet{}, err
	}
	if cached := c.features.Load(); cached != nil {
		c.setFeatureMode(cached)
		return resourcev2.FeatureSet{Traits: slices.Clone(cached.Traits)}, nil
	}
	out, err := c.call(
		announceFeatureExtensions(ctx),
		&resourcepb.Request{Operation: &resourcepb.Request_Features{Features: &resourcepb.FeatureRequest{}}},
	)
	if err != nil {
		return resourcev2.FeatureSet{}, err
	}
	p := out.GetFeatures()
	if p == nil {
		return resourcev2.FeatureSet{}, invalid("unexpected feature result")
	}
	features := resourcev2.FeatureSet{Traits: make([]resourcev2.Feature, len(p.Traits))}
	for i, trait := range p.Traits {
		features.Traits[i] = resourcev2.Feature(trait)
	}
	if err := resourcev2.ValidateFeatures(features); err != nil {
		return resourcev2.FeatureSet{}, err
	}
	c.features.CompareAndSwap(nil, &features)
	cached := c.features.Load()
	c.setFeatureMode(cached)
	return resourcev2.FeatureSet{Traits: slices.Clone(cached.Traits)}, nil
}

func (c *Client) setFeatureMode(features *resourcev2.FeatureSet) {
	if features.Has(resourcev2.FeatureSourceSessions) {
		c.featureMode.Store(1)
	} else {
		c.featureMode.CompareAndSwap(0, 2)
	}
}

// announceFeatureExtensions tells the plugin which extension traits this client
// understands. A plugin that predates the announcement ignores the metadata.
func announceFeatureExtensions(ctx context.Context) context.Context {
	names := make([]string, len(extensionFeatures))
	for i, trait := range extensionFeatures {
		names[i] = string(trait)
	}
	return metadata.AppendToOutgoingContext(ctx, featureExtensionsMetadata, strings.Join(names, ","))
}

// withAnnouncedExtensions drops the extension traits the host did not announce.
// An announcement it cannot read counts as none: it never fails the call, and it
// never costs the host a trait list it can validate.
func withAnnouncedExtensions(ctx context.Context, f resourcev2.FeatureSet) resourcev2.FeatureSet {
	f.Traits = slices.DeleteFunc(slices.Clone(f.Traits), func(trait resourcev2.Feature) bool {
		return slices.Contains(extensionFeatures, trait) && !hostAnnounced(ctx, trait)
	})
	return f
}

func hostAnnounced(ctx context.Context, trait resourcev2.Feature) bool {
	md, _ := metadata.FromIncomingContext(ctx)
	for _, value := range md.Get(featureExtensionsMetadata) {
		if len(value) > maxFeatureExtensionsBytes {
			continue
		}
		for name := range strings.SplitSeq(value, ",") {
			if strings.TrimSpace(name) == string(trait) {
				return true
			}
		}
	}
	return false
}
