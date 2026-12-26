package plugin

import (
	"context"
	"slices"
	"strings"
	"sync"

	"google.golang.org/grpc/metadata"

	logging "github.com/omniviewdev/plugin-sdk/log"
	"github.com/omniviewdev/plugin-sdk/pkg/link"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// A reader refuses a key of a core kind that its SDK does not have, and with it the whole catalog or list of
// connections that holds the key. So a reader names the core kinds it has beyond the ones below, and a plugin, or a
// host that answers for one, leaves out the keys of any other such kind: the type keys and connection keys of a
// catalog, and the keys and sign-ins of a connection. A reader that names none is one from before the announcement.
// A host that answers for a plugin passes on only what it was sent: a key of a kind its own SDK does not have is left
// out by the plugin, and a consumer that has the kind does not get it from that host. The plugin's log names the kind.
// A kind added to the table of package link is gated by this alone. It is not a feature: a feature would be needed
// for each kind.

// linkKindsMetadata is the request metadata that carries the names: a comma-separated list.
const linkKindsMetadata = "omniview-resource-link-kinds"

// The entry comes from the caller, so it is read within a bound: this many values, each of at most
// maxFeatureExtensionsBytes, and a longer one is ignored whole. Only a name equal to one of laterLinkKinds counts, so
// an unknown name is nothing and a name said twice is said once.
const maxLinkKindsValues = 8

// baselineLinkKinds are the core kinds of the readers of link keys up to SDK v0.73.0, which name none. The list is
// frozen: never add to it.
//
//nolint:gochecknoglobals // Read-only table.
var baselineLinkKinds = []string{
	link.KindAWSARN, link.KindAWSAccount, link.KindAWSEC2Instance, link.KindAWSEBSVolume, link.KindAWSEFSFileSystem,
	link.KindAWSEFSAccessPoint, link.KindAWSVPCID, link.KindAWSELBDNS, link.KindAWSProfile, link.KindK8sCluster,
	link.KindDNSName, link.KindIPAddress, link.KindHTTPOrigin, link.KindX509SPKI, link.KindOCIRepository,
	link.KindOCIDigest,
}

// laterLinkKinds are the core kinds of this SDK that a reader has to name.
//
//nolint:gochecknoglobals // Read-only table, made from the table of package link.
var laterLinkKinds = func() []string {
	var names []string
	for _, kind := range link.Core().Kinds() {
		if !slices.Contains(baselineLinkKinds, kind.Name) {
			names = append(names, kind.Name)
		}
	}
	return names
}()

// linkKindsValues writes the names as the values of the entry, none over the bound that a value is read within.
func linkKindsValues(names []string) []string {
	var values []string
	for _, name := range names {
		if last := len(values) - 1; last >= 0 && len(values[last])+1+len(name) <= maxFeatureExtensionsBytes {
			values[last] += "," + name
			continue
		}
		values = append(values, name)
	}
	return values
}

// linkKinds is which kinds a caller reads. It is comparable, so that it can be part of what a catalog is confirmed for.
type linkKinds struct {
	// every is set for a plugin, which is sent what it wrote.
	every bool
	// later are the kinds of laterLinkKinds that the caller named, joined by commas.
	later string
}

// linkKindsOf reads which kinds the caller of an incoming call named.
func linkKindsOf(ctx context.Context) linkKinds {
	values := metadata.ValueFromIncomingContext(ctx, linkKindsMetadata)
	values = values[:min(len(values), maxLinkKindsValues)]
	var named []string
	for _, kind := range laterLinkKinds {
		if slices.ContainsFunc(values, func(value string) bool {
			return len(value) <= maxFeatureExtensionsBytes && listed(value, kind)
		}) {
			named = append(named, kind)
		}
	}
	return linkKinds{every: false, later: strings.Join(named, ",")}
}

// reads reports whether the caller takes a key of the kind. A kind that a plugin adds is never a later core kind.
func (k linkKinds) reads(kind string) bool {
	if k.every || !slices.Contains(laterLinkKinds, kind) || listed(k.later, kind) {
		return true
	}
	if _, said := saidKinds.LoadOrStore([2]string{kind, k.later}, true); !said {
		sayKindLeftOut(kind, k.later)
	}
	return false
}

// saidKinds holds each pair of a kind and a reader whose keys of it were already said to be left out.
//
//nolint:gochecknoglobals // What this process has logged.
var saidKinds sync.Map

// sayKindLeftOut tells an author why a host shows no link: it is replaced by tests.
//
//nolint:gochecknoglobals // A test replaces it.
var sayKindLeftOut = func(kind, reads string) {
	logging.Default().Warnw(context.Background(),
		"keys of a kind are not sent: the reader is built on an SDK that does not have it, and passes none on",
		"kind", kind, "readerNames", reads)
}

func listed(list, name string) bool {
	for item := range strings.SplitSeq(list, ",") {
		if strings.TrimSpace(item) == name {
			return true
		}
	}
	return false
}

// withoutUnreadKinds removes from an encoded response the keys of the kinds that the caller does not read.
func withoutUnreadKinds(out *resourcepb.Response, kinds linkKinds) {
	catalog := out.GetCatalog()
	if catalog == nil {
		return
	}
	catalog.ConnectionKeys = slices.DeleteFunc(catalog.GetConnectionKeys(), func(key *resourcepb.ConnectionKey) bool {
		return !kinds.reads(key.GetKind())
	})
	for _, t := range catalog.GetTypes() {
		t.Keys = slices.DeleteFunc(t.GetKeys(), func(key *resourcepb.KeyField) bool { return !kinds.reads(key.GetKind()) })
	}
}
