package plugin

import (
	"context"
	"slices"
	"testing"

	"google.golang.org/grpc/metadata"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

const commitID = "0123456789abcdef0123456789abcdef01234567"

// commitCatalog declares a key of git.commit beside a key of a kind that every reader of link keys knows.
func commitCatalog() resourcev2.Catalog {
	catalog := linkCatalog()
	for i := range catalog.Types {
		catalog.Types[i].Keys = append(catalog.Types[i].Keys, link.KeyField{Kind: "git.commit", Path: "status.commit"})
	}
	catalog.ConnectionKeys = append(catalog.ConnectionKeys, link.ConnectionKey{Kind: "git.commit", Value: commitID})
	return catalog
}

// reading is the incoming context of a caller that reads link keys and the named later core kinds.
func reading(kinds ...string) context.Context {
	return metadata.NewIncomingContext(context.Background(), metadata.MD{
		featureExtensionsMetadata:      {"linkKeys,connectionKeys,connectionSignIn"},
		"omniview-resource-link-kinds": kinds,
	})
}

func keyKindsSent(catalog *resourcepb.Catalog) ([]string, []string) {
	var types, connection []string
	for _, t := range catalog.GetTypes() {
		for _, key := range t.GetKeys() {
			types = append(types, key.GetKind())
		}
	}
	for _, key := range catalog.GetConnectionKeys() {
		connection = append(connection, key.GetKind())
	}
	return types, connection
}

func checkCommitKeys(t *testing.T, name string, out *resourcepb.Response, want bool) {
	t.Helper()
	declared, connection := keyKindsSent(out.GetCatalog())
	if got := slices.Contains(declared, "git.commit"); got != want {
		t.Errorf("%s: git.commit among the type keys = %v, want %v", name, got, want)
	}
	if got := slices.Contains(connection, "git.commit"); got != want {
		t.Errorf("%s: git.commit among the connection keys = %v, want %v", name, got, want)
	}
	if !slices.Contains(declared, "aws.vpc.id") || !slices.Contains(declared, "acme.serial") ||
		!slices.Contains(connection, "aws.account") {
		t.Errorf("%s: lost a key the reader knows: %v, %v", name, declared, connection)
	}
}

// A reader built before a core kind refuses a catalog that names it, so a catalog carries a key of a later kind only to
// a reader that said it knows it, whether the reader asks a plugin or a host that answers for one.
func TestAKeyOfALaterKindReachesOnlyReadersThatKnowIt(t *testing.T) {
	s := &server{impl: &mixedAuthorityProvider{catalog: commitCatalog()}}
	for name, tc := range map[string]struct {
		ctx  context.Context
		want bool
	}{
		"a reader that says nothing": {reading(), false},
		"a reader of another kind":   {reading("acme.other"), false},
		"a reader of the kind":       {reading("acme.other, git.commit"), true},
	} {
		out, err := s.Call(tc.ctx, environmentCatalogRequest())
		if err != nil {
			t.Fatal(err)
		}
		checkCommitKeys(t, name, out, tc.want)

		delegated, err := resourcev2.ToProtoCatalog(commitCatalog())
		if err != nil {
			t.Fatal(err)
		}
		response := &resourcepb.Response{Result: &resourcepb.Response_Catalog{Catalog: delegated}}
		ProjectDelegatedCatalog(tc.ctx, response)
		checkCommitKeys(t, name+", delegated", response, tc.want)
	}
}

func TestAConnectionOfALaterKindReachesOnlyReadersThatKnowIt(t *testing.T) {
	list := []types.Connection{{
		ID: "one",
		Keys: []link.ConnectionKey{
			{Kind: link.KindAWSAccount, Value: "123456789012"}, {Kind: "git.commit", Value: commitID},
		},
		SignIn: link.SignIns{{Kind: "git.commit", Value: commitID}},
	}}
	for name, tc := range map[string]struct {
		ctx        context.Context
		keys, sign int
	}{
		"a reader that says nothing": {reading(), 1, 0},
		"a reader of the kind":       {reading("git.commit"), 2, 1},
	} {
		for _, value := range []any{list, list[0], types.ConnectionStatus{Connection: &list[0]}} {
			out, err := connectionForHost(tc.ctx, value)
			if err != nil {
				t.Fatal(err)
			}
			var got types.Connection
			switch v := out.(type) {
			case []types.Connection:
				got = v[0]
			case types.Connection:
				got = v
			case types.ConnectionStatus:
				got = *v.Connection
			}
			if len(got.Keys) != tc.keys || len(got.SignIn) != tc.sign {
				t.Errorf("%s, %T: %d keys and %d sign-ins, want %d and %d",
					name, value, len(got.Keys), len(got.SignIn), tc.keys, tc.sign)
			}
		}
		if len(list[0].Keys) != 2 || len(list[0].SignIn) != 1 {
			t.Fatal("the provider's own connection was changed")
		}
	}
}

func TestACatalogConfirmationHoldsOnlyForAReaderOfTheSameKinds(t *testing.T) {
	if catalogProjectionOf(reading(), resourcev2.FeatureSet{}) ==
		catalogProjectionOf(reading("git.commit"), resourcev2.FeatureSet{}) {
		t.Fatal("two readers that are sent different keys share a projection")
	}
}

func TestTheClientSaysWhichLaterKindsItReads(t *testing.T) {
	md, _ := metadata.FromOutgoingContext(AnnounceFeatureExtensions(context.Background()))
	s := &server{impl: &mixedAuthorityProvider{catalog: commitCatalog()}}
	out, err := s.Call(metadata.NewIncomingContext(context.Background(), md), environmentCatalogRequest())
	if err != nil {
		t.Fatal(err)
	}
	checkCommitKeys(t, "this SDK", out, true)
}
