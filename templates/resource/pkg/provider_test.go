package main

import (
	"context"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The provider is asked as the app asks it: connect, read the catalog, list, then read one.
func TestTheNotesAreListedAndRead(t *testing.T) {
	ctx := context.Background()
	provider, err := newProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := provider.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	if _, err = provider.LoadConnections(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = provider.StartConnection(ctx, connectionID); err != nil {
		t.Fatal(err)
	}
	route := resourcev2.AccessRoute{Connection: connectionID}
	offered, err := provider.Catalog(ctx, resourcev2.CatalogRequest{Route: route})
	if err != nil {
		t.Fatal(err)
	}
	// What the app would refuse of a catalog is refused here.
	if err = resourcev2.ValidateAuthoredCatalog(offered); err != nil {
		t.Fatal(err)
	}
	ctx = resourcev2.WithCatalogRevisionForRoute(ctx, offered.Provider, route, offered.Revision)

	var listed []resourcev2.Record
	var cursor *string
	for {
		page, pageErr := provider.Enumerate(ctx, resourcev2.EnumerateRequest{
			Target: resourcev2.ReadTarget{
				Route: route, Provider: pluginID, Authority: "test", Type: noteType,
				Scope: resourcev2.QueryScope{}, Representation: format,
			},
			PageSize: 1,
			Cursor:   cursor,
		})
		if pageErr != nil {
			t.Fatal(pageErr)
		}
		listed = append(listed, page.Records...)
		if cursor = page.NextCursor; cursor == nil {
			break
		}
	}
	if len(listed) != len(notes) {
		t.Fatalf("%d notes are listed, of %d", len(listed), len(notes))
	}

	read, err := provider.Get(ctx, resourcev2.GetRequest{
		Route: route, Reference: listed[0].Reference, Representation: format,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := read.Body.Map[ownerField].String; got != notes[0].owner {
		t.Fatalf("the owner is %q", got)
	}
}
