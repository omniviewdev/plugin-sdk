package plugin

import (
	"context"
	"slices"
	"strings"

	"google.golang.org/grpc/metadata"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// baselineFeatures is the trait list every host can read: exactly what
// ValidateFeatures accepted in SDK v0.26.0, the last release before extension
// traits. A host refuses a trait it does not know with UNSUPPORTED, and a host that
// cannot validate what a plugin advertises does not start the plugin, so a trait
// outside this list is stated only to a host that announced it. The list is frozen:
// never add to it, whatever the age of a trait. A trait missing from it is merely
// withheld from hosts that do not announce it; one added to it wrongly would cost
// every older host its plugin.
var baselineFeatures = []resourcev2.Feature{
	"connections", "connectionReadiness", "connectionBrowser", "connectionOverlay", "scopeValues",
	"presentation", "schemaResolver", "schemaDocuments", "relationships", "health", "actionCatalog",
	"streamingActions", "sourceSessions", "bestEffortUpdates", "connectionMetadata",
}

// extensionFeatures are the traits beyond the baseline that this client announces it
// understands: every trait ValidateFeatures accepts that v0.26.0 did not. A trait
// added later is added here once this SDK's host side can use it. Forgetting to is
// safe, since a plugin withholds every trait outside the baseline that the host did
// not announce: the trait is merely never stated.
// A trait that gives the host a duty is in dutyFeatures instead.
var extensionFeatures = []resourcev2.Feature{
	resourcev2.FeatureScopeValuesWatch, resourcev2.FeatureDerivedFacts, resourcev2.FeatureEnvironmentIdentity,
	resourcev2.FeatureHistoryDeclarations, resourcev2.FeatureActionCancellation,
	resourcev2.FeaturePreparedActions, resourcev2.FeatureActionReceipts, resourcev2.FeatureActionPreview,
	resourcev2.FeatureLinkKeys, resourcev2.FeatureConnectionKeys, resourcev2.FeatureActionAccess,
	resourcev2.FeaturePointReads, resourcev2.FeatureSearchMetadata, resourcev2.FeatureTypePresentation,
	resourcev2.FeatureMutationDryRun, resourcev2.FeatureMutationPatch, resourcev2.FeatureStatusConditions,
	resourcev2.FeatureAgentValues, resourcev2.FeatureActionRevision, resourcev2.FeatureConnectionSignIn,
	resourcev2.FeatureConnectionFormerIDs, resourcev2.FeatureCatalogUnread,
	resourcev2.FeatureConditionsWithoutStatus,
	// Announced by itself: a host that does not read it loses only a warning, and one that only raised its
	// SDK is not left silently without it.
	resourcev2.FeatureDeletesContents, resourcev2.FeatureSessionProgress, resourcev2.FeatureTypePlural,
	resourcev2.FeatureActionAgentOnly, resourcev2.FeatureActionReversedBy, resourcev2.FeatureStartRefusal,
	resourcev2.FeatureConnectionWait,
	resourcev2.FeatureStreamWriteProof, resourcev2.FeatureConnectionClientID,
	resourcev2.FeatureLeavingField,
	resourcev2.FeatureActionFormPaths,
	resourcev2.FeatureWrites,
}

// dutyFeatures are the traits that ask a host to do something with what it is sent. A host that does not do it would
// show or store what it must not, so the SDK announces none of them: the host does, with Client.Announce.
//
//nolint:gochecknoglobals // Read-only table.
var dutyFeatures = []resourcev2.Feature{
	resourcev2.FeatureActivityRun, resourcev2.FeatureActionFormHints, resourcev2.FeatureActionPlan,
	resourcev2.FeatureConnectionTarget, resourcev2.FeatureConnectionUnpromptedSignIn,
	resourcev2.FeatureConnectionAccepted,
}

const (
	// featureExtensionsMetadata is the request metadata of every call and source open
	// that carries the announcement: a comma-separated list of trait names. A plugin
	// reads at most maxFeatureExtensionsBytes of a value and ignores a longer one whole,
	// as it ignores a name it does not know, so no announcement can fail the call.
	featureExtensionsMetadata = "omniview-resource-feature-extensions"
	maxFeatureExtensionsBytes = 1024
)

// Features negotiates optional remote traits independently of Client's method set.
func (c *Client) Features(ctx context.Context) (resourcev2.FeatureSet, error) {
	cached, err := c.negotiateFeatures(ctx)
	if err != nil {
		return resourcev2.FeatureSet{}, err
	}
	return resourcev2.FeatureSet{Traits: slices.Clone(cached.Traits)}, nil
}

// negotiateFeatures returns the client's immutable cached traits.
func (c *Client) negotiateFeatures(ctx context.Context) (*resourcev2.FeatureSet, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if cached := c.features.Load(); cached != nil {
		c.setFeatureMode(cached)
		return cached, nil
	}
	out, err := c.call(
		ctx,
		&resourcepb.Request{Operation: &resourcepb.Request_Features{Features: &resourcepb.FeatureRequest{}}},
	)
	if err != nil {
		return nil, err
	}
	p := out.GetFeatures()
	if p == nil {
		return nil, invalid("unexpected feature result")
	}
	features := resourcev2.FeatureSet{Traits: make([]resourcev2.Feature, len(p.Traits))}
	for i, trait := range p.Traits {
		features.Traits[i] = resourcev2.Feature(trait)
	}
	if err := resourcev2.ValidateFeatures(features); err != nil {
		return nil, err
	}
	c.features.CompareAndSwap(nil, &features)
	cached := c.features.Load()
	c.setFeatureMode(cached)
	return cached, nil
}

func (c *Client) setFeatureMode(features *resourcev2.FeatureSet) {
	if features.Has(resourcev2.FeatureSourceSessions) {
		c.featureMode.Store(1)
	} else {
		c.featureMode.CompareAndSwap(0, 2)
	}
}

// announceFeatureExtensions tells the plugin which extension traits this client
// understands. Client announces on every call and source open, since a plugin
// withholds what a call did not announce: traits, derived facts, environment
// fingerprints, history declarations, action cancellation, affected-resource
// receipts, link keys and the core kinds it reads, the keys of a connection, type presentation and its status
// conditions, and what agents may read. A plugin that predates the announcement ignores the metadata.
func announceFeatureExtensions(ctx context.Context, duties ...resourcev2.Feature) context.Context {
	names := make([]string, 0, len(extensionFeatures)+len(duties))
	for _, trait := range slices.Concat(extensionFeatures, duties) {
		names = append(names, string(trait))
	}
	pairs := []string{featureExtensionsMetadata, strings.Join(names, ",")}
	for _, value := range linkKindsValues(laterLinkKinds) {
		pairs = append(pairs, linkKindsMetadata, value)
	}
	return metadata.AppendToOutgoingContext(ctx, pairs...)
}

// announcesDerivedFacts reports whether the caller of an incoming call or source
// open announced FeatureDerivedFacts.
func announcesDerivedFacts(ctx context.Context) bool {
	return announcesFeature(ctx, resourcev2.FeatureDerivedFacts)
}

// announcesEnvironmentIdentity reports whether the caller of an incoming call
// announced FeatureEnvironmentIdentity.
func announcesEnvironmentIdentity(ctx context.Context) bool {
	return announcesFeature(ctx, resourcev2.FeatureEnvironmentIdentity)
}

// announcesHistoryDeclarations reports whether the caller of an incoming call
// announced FeatureHistoryDeclarations.
func announcesHistoryDeclarations(ctx context.Context) bool {
	return announcesFeature(ctx, resourcev2.FeatureHistoryDeclarations)
}

// announcesLinkKeys reports whether the caller of an incoming call announced
// FeatureLinkKeys.
func announcesLinkKeys(ctx context.Context) bool {
	return announcesFeature(ctx, resourcev2.FeatureLinkKeys)
}

// announcesConnectionKeys reports whether the caller of an incoming call announced
// FeatureConnectionKeys: a host that reads the keys member of a connection. An older host
// refuses a connection with a member it does not know.
func announcesConnectionKeys(ctx context.Context) bool {
	return announcesFeature(ctx, resourcev2.FeatureConnectionKeys)
}

// announcesConnectionSignIn reports whether the caller of an incoming call announced
// FeatureConnectionSignIn: a host that reads the signIn member of a connection.
func announcesConnectionSignIn(ctx context.Context) bool {
	return announcesFeature(ctx, resourcev2.FeatureConnectionSignIn)
}

// announcesConnectionFormerIDs reports whether the caller of an incoming call announced
// FeatureConnectionFormerIDs: a host that reads the formerIds member of a connection.
func announcesConnectionFormerIDs(ctx context.Context) bool {
	return announcesFeature(ctx, resourcev2.FeatureConnectionFormerIDs)
}

// announcesActionCancellation reports whether the caller of an incoming call announced
// FeatureActionCancellation: a host that reads the error_message field of an action
// event. An older host refuses a resource message with a field it does not know.
func announcesActionCancellation(ctx context.Context) bool {
	return announcesFeature(ctx, resourcev2.FeatureActionCancellation)
}

// announcesActionReceipts reports whether the caller can read affected events.
func announcesActionReceipts(ctx context.Context) bool {
	return announcesFeature(ctx, resourcev2.FeatureActionReceipts)
}

// announcesActivityRun reports whether the caller keeps the run of an activity presentation.
func announcesActivityRun(ctx context.Context) bool {
	return announcesFeature(ctx, resourcev2.FeatureActivityRun)
}

// announcesActionPreview reports whether the caller of an incoming call announced
// FeatureActionPreview: a host that reads the preview_json arm of a response. A dry run
// from a caller that did not is refused, as the trait is not stated to it.
func announcesActionPreview(ctx context.Context) bool {
	return announcesFeature(ctx, resourcev2.FeatureActionPreview)
}

// Announced reports whether the caller of an incoming call reads what feature stands for, for the services beside the
// resource one. Their clients announce with AnnounceFeatureExtensions.
func Announced(ctx context.Context, feature resourcev2.Feature) bool {
	return announcesFeature(ctx, feature)
}

// announcesFeature reports whether the caller of an incoming call announced trait.
// A call asks it once for each trait, so it copies this one value and not all the
// metadata, as metadata.FromIncomingContext does.
func announcesFeature(ctx context.Context, trait resourcev2.Feature) bool {
	return announcedIn(metadata.ValueFromIncomingContext(ctx, featureExtensionsMetadata), trait)
}

// serverFeatures combines the provider's announced traits with those served
// by the action transport itself. previews says whether the provider answers a dry
// run, which only the provider can do. It never modifies the provider's list.
func serverFeatures(ctx context.Context, f resourcev2.FeatureSet, previews bool) resourcev2.FeatureSet {
	f = withAnnouncedExtensions(ctx, f)
	md, _ := metadata.FromIncomingContext(ctx)
	announced := md.Get(featureExtensionsMetadata)
	for _, trait := range [...]resourcev2.Feature{
		resourcev2.FeatureActionCancellation, resourcev2.FeaturePreparedActions, resourcev2.FeatureActionReceipts,
		resourcev2.FeatureConnectionAccepted,
	} {
		if announcedIn(announced, trait) && !f.Has(trait) {
			f.Traits = append(f.Traits, trait)
		}
	}
	if previews && announcedIn(announced, resourcev2.FeatureActionPreview) && !f.Has(resourcev2.FeatureActionPreview) {
		f.Traits = append(f.Traits, resourcev2.FeatureActionPreview)
	}
	return f
}

// withAnnouncedExtensions drops every trait outside the baseline that the host did
// not announce, whatever the trait is called. An announcement it cannot read counts
// as none: it never fails the call, and it never costs the host a trait list it can
// validate. f is the provider's own list and is never rewritten.
func withAnnouncedExtensions(ctx context.Context, f resourcev2.FeatureSet) resourcev2.FeatureSet {
	md, _ := metadata.FromIncomingContext(ctx)
	announced := md.Get(featureExtensionsMetadata)
	f.Traits = slices.DeleteFunc(slices.Clone(f.Traits), func(trait resourcev2.Feature) bool {
		return !slices.Contains(baselineFeatures, trait) && !announcedIn(announced, trait)
	})
	return f
}

func announcedIn(values []string, trait resourcev2.Feature) bool {
	for _, value := range values {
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
