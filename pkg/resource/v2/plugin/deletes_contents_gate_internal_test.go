package plugin

import (
	"strings"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func containerCatalog() resourcev2.Catalog {
	catalog := presentationCatalog()
	catalog.Types[0].DeletesContents = true
	return catalog
}

// A host that predates the flag refuses a catalog that carries a member it does not know: it is sent none, one that
// announces it is sent it, and a consumer plugin is answered by what it announced.
func TestDeletesContentsReachesOnlyHostsThatAnnouncedIt(t *testing.T) {
	if !strings.Contains(thisSDKAnnounces, "deletesContents") {
		t.Fatal("the client of this SDK does not announce deletesContents by itself")
	}
	older := strings.ReplaceAll(thisSDKAnnounces, "deletesContents", "")
	for announced, want := range map[string]bool{thisSDKAnnounces: true, older: false, "": false} {
		if got := sentCatalog(t, containerCatalog(), announced).GetCatalog().GetTypes()[0].GetDeletesContents(); got != want {
			t.Errorf("announced %q: sent %v, want %v", announced, got, want)
		}
		out := sentCatalog(t, containerCatalog(), thisSDKAnnounces)
		ProjectDelegatedCatalog(announcing(announced), out)
		if got := out.GetCatalog().GetTypes()[0].GetDeletesContents(); got != want {
			t.Errorf("delegated, announced %q: sent %v, want %v", announced, got, want)
		}
	}
}

// What the plugin declared is what the client reads.
func TestDeletesContentsIsRead(t *testing.T) {
	sent := sentCatalog(t, containerCatalog(), thisSDKAnnounces)
	catalog, err := resourcev2.FromProtoCatalog(sent.GetCatalog())
	if err != nil {
		t.Fatal(err)
	}
	if !catalog.Types[0].DeletesContents {
		t.Fatal("the client did not read the declaration")
	}
}
