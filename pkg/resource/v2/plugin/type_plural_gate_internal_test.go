package plugin

import (
	"strings"
	"testing"
	"unicode/utf8"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func pluralCatalog(plural string) resourcev2.Catalog {
	catalog := presentationCatalog()
	catalog.Types[0].Plural = plural
	return catalog
}

// A host that predates the plural refuses a catalog that carries a member it does not know: it is sent none, one that
// announces it is sent it, and a consumer plugin is answered by what it announced.
func TestTypePluralReachesOnlyHostsThatAnnouncedIt(t *testing.T) {
	if !strings.Contains(thisSDKAnnounces, "typePlural") {
		t.Fatal("the client of this SDK does not announce typePlural by itself")
	}
	older := strings.ReplaceAll(thisSDKAnnounces, "typePlural", "")
	for announced, want := range map[string]string{thisSDKAnnounces: "Policies", older: "", "": ""} {
		sent := sentCatalog(t, pluralCatalog("Policies"), announced)
		if got := sent.GetCatalog().GetTypes()[0].GetPlural(); got != want {
			t.Errorf("announced %q: sent %q, want %q", announced, got, want)
		}
		out := sentCatalog(t, pluralCatalog("Policies"), thisSDKAnnounces)
		ProjectDelegatedCatalog(announcing(announced), out)
		if got := out.GetCatalog().GetTypes()[0].GetPlural(); got != want {
			t.Errorf("delegated, announced %q: sent %q, want %q", announced, got, want)
		}
	}
	catalog, err := resourcev2.FromProtoCatalog(sentCatalog(t, pluralCatalog("Policies"), thisSDKAnnounces).GetCatalog())
	if err != nil {
		t.Fatal(err)
	}
	if catalog.Types[0].Plural != "Policies" {
		t.Fatalf("the client read %q", catalog.Types[0].Plural)
	}
}

// The plural stands in the host's own sentences: one line, and not unbounded. One that is not costs itself alone for a
// host, and an author is told.
func TestABadTypePluralCostsOnlyItself(t *testing.T) {
	for plural, admitted := range map[string]bool{
		"": true, "Network Policies": true, "Zugänge": true,
		"two\nlines": false, " padded": false,
		"not \xff text": false, "bidi\u202e": false, strings.Repeat("a", resourcev2.MaxPluralBytes+1): false,
	} {
		catalog := pluralCatalog(plural)
		if err := resourcev2.ValidateCatalog(catalog); err != nil {
			t.Errorf("plural %q refuses the whole catalog: %v", plural, err)
		}
		if err := resourcev2.ValidateAuthoredCatalog(catalog); (err == nil) != admitted {
			t.Errorf("plural %q: an author's test answers %v, want admitted %v", plural, err, admitted)
		}
		read, err := resourcev2.FromProtoCatalog(sentCatalog(t, catalog, thisSDKAnnounces).GetCatalog())
		if err != nil {
			t.Fatal(err)
		}
		want, dropped := plural, 0
		if !admitted {
			want, dropped = "", 1
		}
		if !utf8.ValidString(plural) {
			dropped = 0 // It cannot be sent, so the host has nothing to count.
		}
		if read.Types[0].Plural != want || read.Dropped.Plural != dropped {
			t.Errorf("plural %q: the host read %q and dropped %d", plural, read.Types[0].Plural, read.Dropped.Plural)
		}
	}
}
