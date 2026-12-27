package main

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

const (
	// pluginID is the id of plugin.yaml.
	pluginID = "template-resource"
	noteType = "note"
	// format names how a note's body is written. A plugin of an API often calls it "native".
	format         = "native"
	formatRevision = "1"
	connectionID   = "local"
	// The fields of a note's body, which the columns of the list read.
	ownerField = "owner"
	textField  = "text"
	// idDimension is what a list is narrowed by to read one note: its values are the notes' IDs.
	idDimension = "name"
)

// noteSchema says what the body of a note holds. The app draws a column, and a value on the note's page, only for what
// this declares: add a field here when you add it to record.
const noteSchema = `{"type":"object","properties":{"owner":{"type":"string"},"text":{"type":"string"}}}`

type note struct{ id, owner, text string }

// notes is what the plugin lists. Yours comes from a file, an API or a database: read it in listNotes and getNote.
//
//nolint:gochecknoglobals // The data of the template.
var notes = []note{
	{"checkout", "Payments", "Ask before a restart during a sale."},
	{"search", "Discovery", "Rebuilds its index for a minute after it starts."},
}

// client is what a started connection holds, such as the client of an API.
type client struct{}

// provider is the SDK's controller, which also gives the schema of a note.
type provider struct {
	*resourcev2.Controller[client]
}

// newProvider serves one connection with one type. The SDK's controller checks every request against the catalog, and
// gives listNotes and getNote the client of the connection that the request names.
func newProvider() (*provider, error) {
	controller, err := resourcev2.NewController(resourcev2.Config[client]{
		Catalog: catalog,
		Registrations: []resourcev2.Registration[client]{
			{Type: noteType, Get: getNote, Enumerate: listNotes},
		},
		Lifecycle: &resourcev2.Lifecycle[client]{
			LoadConnections: connections,
			CreateClient:    func(context.Context, types.Connection) (*client, error) { return &client{}, nil },
			DestroyClient:   func(context.Context, *client) error { return nil },
		},
	})
	if err != nil {
		return nil, err
	}
	return &provider{controller}, nil
}

// Features adds the schema to what the controller says it does.
func (p *provider) Features(ctx context.Context) (resourcev2.FeatureSet, error) {
	features, err := p.Controller.Features(ctx)
	if err != nil {
		return resourcev2.FeatureSet{}, err
	}
	features.Traits = append(features.Traits, resourcev2.FeatureSchemaResolver)
	return features, nil
}

// ResolveSchema gives the schema of a note.
func (p *provider) ResolveSchema(
	_ context.Context, request resourcev2.SchemaRequest,
) (resourcev2.SchemaBinding, error) {
	if request.Type != noteType || request.Target.Representation == nil {
		return resourcev2.SchemaBinding{}, resourcev2.NewError("UNSUPPORTED", "There is no schema for that.")
	}
	revision := "1"
	return resourcev2.SchemaBinding{
		State: "available", Revision: &revision,
		Dialect: resourcev2.DialectJSONSchema202012, Document: json.RawMessage(noteSchema),
	}, nil
}

// connections are the ones that a person can open: here the notes in this program, connected when the plugin starts.
func connections(context.Context) ([]types.Connection, error) {
	return []types.Connection{{
		ID:   connectionID,
		Name: "Local",
		Lifecycle: types.ConnectionLifecycle{AutoConnect: &types.ConnectionAutoConnect{
			Enabled:  true,
			Triggers: []types.ConnectionAutoConnectTrigger{types.ConnectionAutoConnectTriggerPluginStart},
			Retry:    types.ConnectionAutoConnectRetryNone,
		}},
	}}, nil
}

// catalog says which types there are, what can be done with them and how the app shows them.
func catalog(_ context.Context, _ resourcev2.CatalogRequest) (resourcev2.Catalog, error) {
	return resourcev2.Catalog{
		Provider: pluginID,
		// Change it when the catalog changes.
		Revision: "1",
		Coverage: complete(),
		Types: []resourcev2.ResourceType{{
			Type:                  noteType,
			DisplayName:           "Note",
			IdentityDimensions:    []resourcev2.Dimension{},
			QueryDimensions:       []resourcev2.Dimension{{Name: idDimension, SelectsID: true}},
			Representations:       []resourcev2.Representation{{ID: format, Revision: formatRevision}},
			DefaultRepresentation: format,
			Capabilities: []resourcev2.Capability{
				{Operation: resourcev2.OperationEnumerate, Scope: anyID()},
				{Operation: resourcev2.OperationGet, Scope: anyID()},
			},
			// The columns of the app's list, beside the name.
			Presentation: &resourcev2.TypePresentation{Columns: []resourcev2.ColumnHint{
				{ID: ownerField, Title: "Owner", Path: resourcev2.FieldPath{ownerField}, Cell: resourcev2.CellKindText},
				{ID: textField, Title: "Text", Path: resourcev2.FieldPath{textField}, Cell: resourcev2.CellKindText},
			}},
		}},
	}, nil
}

// anyID is the scope of a type's operations: every note.
func anyID() resourcev2.QueryScope {
	return resourcev2.QueryScope{{Dimension: idDimension, Match: resourcev2.ScopeAny}}
}

// selected are the notes that the request asks for: all of them, or those whose IDs it names.
func selected(scope resourcev2.QueryScope) []note {
	for _, constraint := range scope {
		if constraint.Dimension == idDimension && constraint.Match == resourcev2.ScopeOneOf && constraint.Values != nil {
			unnamed := func(n note) bool { return !slices.Contains(*constraint.Values, n.id) }
			return slices.DeleteFunc(slices.Clone(notes), unnamed)
		}
	}
	return notes
}

// listNotes gives one page of the notes, from where the cursor of the page before it stopped.
func listNotes(_ context.Context, _ *client, request resourcev2.EnumerateRequest) (resourcev2.SourcePage, error) {
	found := selected(request.Target.Scope)
	start := 0
	if request.Cursor != nil {
		at, err := strconv.Atoi(*request.Cursor)
		if err != nil || at < 0 || at > len(found) {
			return resourcev2.SourcePage{}, resourcev2.NewError("INVALID_REQUEST", "The list cannot go on from there.")
		}
		start = at
	}
	end := len(found)
	var next *string
	if size := int(request.PageSize); size > 0 && end-start > size {
		end = start + size
		cursor := strconv.Itoa(end)
		next = &cursor
	}
	records := make([]resourcev2.Record, 0, end-start)
	for _, n := range found[start:end] {
		records = append(records, record(request.Target.Authority, n))
	}
	total := strconv.Itoa(len(found))
	return resourcev2.SourcePage{
		Records:     records,
		NextCursor:  next,
		Count:       resourcev2.Count{Kind: "exact", Value: &total},
		Coverage:    complete(),
		Consistency: resourcev2.ConsistencyPointInTime,
	}, nil
}

// getNote gives the one note that the request names.
func getNote(_ context.Context, _ *client, request resourcev2.GetRequest) (resourcev2.Record, error) {
	for _, n := range notes {
		if n.id == request.Reference.Address.ID {
			return record(request.Reference.Address.Authority, n), nil
		}
	}
	return resourcev2.Record{}, resourcev2.NewError("NOT_FOUND", "There is no such note.")
}

// complete says that nothing is left out of what was read.
func complete() resourcev2.Coverage { return resourcev2.Coverage{Kind: "complete", Paths: []string{}} }

// record is a note as the app reads it. The app names the authority; give it back.
func record(authority string, n note) resourcev2.Record {
	text := func(s string) resourcev2.Value { return resourcev2.Value{Kind: "string", String: s} }
	return resourcev2.Record{
		Reference: resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{
			Provider: pluginID, Authority: authority, Type: noteType, Scope: []resourcev2.ScopeEntry{}, ID: n.id,
		}},
		Representation: resourcev2.Representation{ID: format, Revision: formatRevision},
		Body: resourcev2.Value{Kind: "map", Map: map[string]resourcev2.Value{
			ownerField: text(n.owner), textField: text(n.text),
		}},
		Coverage: complete(),
	}
}
