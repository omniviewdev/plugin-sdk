package main

import (
	"context"
	"encoding/json"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// connected asks the provider as the app does first: connect, then read the catalog. It gives the context and the route
// that every later request is made with, and the type.
func connected(t *testing.T) (context.Context, *provider, resourcev2.AccessRoute, resourcev2.ResourceType) {
	t.Helper()
	ctx := context.Background()
	p, err := newProvider()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if closeErr := p.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})
	if _, err = p.LoadConnections(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = p.StartConnection(ctx, connectionID); err != nil {
		t.Fatal(err)
	}
	route := resourcev2.AccessRoute{Connection: connectionID}
	offered, err := p.Catalog(ctx, resourcev2.CatalogRequest{Route: route})
	if err != nil {
		t.Fatal(err)
	}
	// What the app would refuse of a catalog is refused here.
	if err = resourcev2.ValidateAuthoredCatalog(offered); err != nil {
		t.Fatal(err)
	}
	ctx = resourcev2.WithCatalogRevisionForRoute(ctx, offered.Provider, route, offered.Revision)
	return ctx, p, route, offered.Types[0]
}

func TestTheNotesAreListedAndRead(t *testing.T) {
	ctx, p, route, descriptor := connected(t)

	// The app lists with every dimension of the type left open.
	all := resourcev2.QueryScope{}
	for _, dimension := range descriptor.QueryDimensions {
		all = append(all, resourcev2.ScopeConstraint{Dimension: dimension.Name, Match: resourcev2.ScopeAny})
	}

	var listed []resourcev2.Record
	var cursor *string
	for {
		page, pageErr := p.Enumerate(ctx, resourcev2.EnumerateRequest{
			Target: resourcev2.ReadTarget{
				Route: route, Provider: pluginID, Authority: "test", Type: noteType,
				Scope: all, Representation: format,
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

	read, err := p.Get(ctx, resourcev2.GetRequest{
		Route: route, Reference: listed[0].Reference, Representation: format,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := read.Body.Map[ownerField].String; got != notes[0].owner {
		t.Fatalf("the owner is %q", got)
	}
}

// The page of one note reads it with a list that is narrowed to its ID. Without this the app shows no values of it.
func TestOneNoteIsReadByItsID(t *testing.T) {
	ctx, p, route, descriptor := connected(t)
	last := resourcev2.ResourceAddress{
		Provider: pluginID, Authority: "test", Type: noteType, Scope: []resourcev2.ScopeEntry{}, ID: notes[len(notes)-1].id,
	}
	one, err := resourcev2.ScopeForPointRead(last, descriptor)
	if err != nil {
		t.Fatal(err)
	}
	target := resourcev2.ReadTarget{
		Route: route, Provider: pluginID, Authority: last.Authority, Type: noteType, Scope: one, Representation: format,
	}
	if _, ok := resourcev2.PointReadAddress(target, descriptor); !ok {
		t.Fatal("the type does not say how one note is read by its ID")
	}
	page, err := p.Enumerate(ctx, resourcev2.EnumerateRequest{Target: target, PageSize: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Records) != 1 || page.Records[0].Reference.Address.ID != last.ID {
		t.Fatalf("a list narrowed to %q gives %d notes", last.ID, len(page.Records))
	}
}

// The app draws a column only for a value that the schema of the type declares.
func TestEveryColumnIsInTheSchema(t *testing.T) {
	provider, err := newProvider()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if closeErr := provider.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	}()
	resolver, ok := any(provider).(resourcev2.SchemaResolver)
	if !ok {
		t.Fatal("the plugin gives no schema, so the list has no columns")
	}
	features, err := resourcev2.DetectFeatures(context.Background(), provider)
	if err != nil || !features.Has(resourcev2.FeatureSchemaResolver) {
		t.Fatalf("the plugin does not say that it gives schemas: %v", err)
	}
	representation := resourcev2.Representation{ID: format, Revision: formatRevision}
	binding, err := resolver.ResolveSchema(context.Background(), resourcev2.SchemaRequest{
		Route: resourcev2.AccessRoute{Connection: connectionID}, Type: noteType,
		Target: resourcev2.SchemaTarget{Representation: &representation},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err = resourcev2.ValidateSchemaBinding(binding); err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties map[string]struct {
			Type string `json:"type"`
		} `json:"properties"`
	}
	if err = json.Unmarshal(binding.Document, &schema); err != nil {
		t.Fatal(err)
	}
	offered, err := catalog(context.Background(), resourcev2.CatalogRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for _, column := range offered.Types[0].Presentation.Columns {
		if len(column.Path) != 1 || schema.Properties[column.Path[0]].Type == "" {
			t.Errorf("the schema does not declare the column %q", column.Title)
		}
	}
}
