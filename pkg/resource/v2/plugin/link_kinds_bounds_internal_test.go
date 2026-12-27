package plugin

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"google.golang.org/grpc/metadata"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// The list is what every reader without the announcement has: up to SDK v0.73.0 a reader of link keys has at most
// these, and names none. A kind added to it is sent to readers that refuse the whole catalog that names it.
func TestTheKindsOfReadersUpToV0730AreFrozen(t *testing.T) {
	assert.Equal(t, []string{
		"aws.arn", "aws.account", "aws.ec2.instance", "aws.ebs.volume", "aws.efs.filesystem", "aws.efs.accesspoint",
		"aws.vpc.id", "aws.elb.dns", "aws.profile", "k8s.cluster", "dns.name", "ip.address", "http.origin",
		"x509.spki", "oci.repository", "oci.digest",
	}, baselineLinkKinds)
}

// The entry comes from the caller: it is read within a bound, a name it does not know is nothing, and a name said
// twice is said once.
func TestTheNamedKindsAreReadWithinABound(t *testing.T) {
	read := func(values ...string) string {
		return linkKindsOf(metadata.NewIncomingContext(
			context.Background(), metadata.MD{linkKindsMetadata: values})).later
	}
	assert.Equal(t, "git.commit", read("git.commit,git.commit", "git.commit"), "one set")
	assert.Empty(t, read("GIT.COMMIT", "git.commit\x00", "nothing.such", "", ",,,"), "unknown names")
	assert.Empty(t, read("git.commit,"+strings.Repeat("a", maxFeatureExtensionsBytes)), "a value over the bound")
	many := make([]string, maxLinkKindsValues+1)
	many[maxLinkKindsValues] = "git.commit"
	assert.Empty(t, read(many...), "a value past the count")
	many[0] = "git.repository"
	assert.Equal(t, "git.repository", read(many...))
	// This SDK's own announcement stays inside the bounds, or no plugin would read it.
	assert.LessOrEqual(t, len(linkKindsValues(laterLinkKinds)), maxLinkKindsValues)
}

// A list that one value cannot hold is split over several, none over the bound and no name cut.
func TestALongListOfKindsIsSplitOverValues(t *testing.T) {
	names := make([]string, 200)
	for i := range names {
		names[i] = fmt.Sprintf("group.kind-number-%03d", i)
	}
	values := linkKindsValues(names)
	require.Greater(t, len(values), 1)
	for _, value := range values {
		assert.LessOrEqual(t, len(value), maxFeatureExtensionsBytes)
	}
	assert.Equal(t, names, strings.Split(strings.Join(values, ","), ","))
}

// A catalog reaches the last reader through a middle one, which reads it from the plugin and answers for it. What the
// plugin leaves out for the middle reader is not there to pass on.
func TestAMiddleReaderPassesOnWhatItWasSent(t *testing.T) {
	saidKinds.Clear()
	var said []string
	previous := sayKindLeftOut
	sayKindLeftOut = func(kind, _ string) { said = append(said, kind) }
	defer func() { sayKindLeftOut = previous }()

	source := &server{impl: &mixedAuthorityProvider{catalog: commitCatalog()}}
	for name, tc := range map[string]struct {
		middle context.Context
		want   bool
		said   []string
	}{
		"a middle reader that knows the kind":  {reading("git.commit"), true, nil},
		"a middle reader from before the kind": {reading(), false, []string{"git.commit"}},
	} {
		saidKinds.Clear()
		said = nil
		sent, err := source.Call(tc.middle, environmentCatalogRequest())
		require.NoError(t, err, name)
		held, err := resourcev2.FromProtoCatalog(sent.GetCatalog())
		require.NoError(t, err, name)
		again, err := resourcev2.ToProtoCatalog(held)
		require.NoError(t, err, name)
		out := &resourcepb.Response{Result: &resourcepb.Response_Catalog{Catalog: again}}
		ProjectDelegatedCatalog(reading("git.commit"), out)
		checkCommitKeys(t, name, out, tc.want)
		assert.Equal(t, tc.said, said, name)
	}
}

// The Ceph kinds came after the frozen list, so a reader that does not name them, one from before them or one that
// names only the Git kinds, is sent none of their keys, and a reader that names them is sent all.
func TestTheCephKindsAreLeftOutForAReaderThatDoesNotNameThem(t *testing.T) {
	ceph := []string{"ceph.fsid", "ceph.host", "ceph.pool", "ceph.rbd.image"}
	for _, kind := range ceph {
		assert.Contains(t, laterLinkKinds, kind)
		assert.NotContains(t, baselineLinkKinds, kind)
		assert.False(t, linkKinds{every: false, later: ""}.reads(kind), kind)
		assert.False(t, linkKinds{every: false, later: "git.commit,git.repository"}.reads(kind), kind)
		assert.True(t, linkKinds{every: false, later: strings.Join(laterLinkKinds, ",")}.reads(kind), kind)
	}
}
