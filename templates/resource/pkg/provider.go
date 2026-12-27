package main

import (
	"context"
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
)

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

// newProvider serves one connection with one type. The SDK's controller checks every request against the catalog, and
// gives listNotes and getNote the client of the connection that the request names.
func newProvider() (*resourcev2.Controller[client], error) {
	return resourcev2.NewController(resourcev2.Config[client]{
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
			QueryDimensions:       []resourcev2.Dimension{},
			Representations:       []resourcev2.Representation{{ID: format, Revision: formatRevision}},
			DefaultRepresentation: format,
			Capabilities: []resourcev2.Capability{
				{Operation: resourcev2.OperationEnumerate, Scope: resourcev2.QueryScope{}},
				{Operation: resourcev2.OperationGet, Scope: resourcev2.QueryScope{}},
			},
			// The columns of the app's list, beside the name.
			Presentation: &resourcev2.TypePresentation{Columns: []resourcev2.ColumnHint{
				{ID: ownerField, Title: "Owner", Path: resourcev2.FieldPath{ownerField}, Cell: resourcev2.CellKindText},
				{ID: textField, Title: "Note", Path: resourcev2.FieldPath{textField}, Cell: resourcev2.CellKindText},
			}},
		}},
	}, nil
}

// listNotes gives one page of the notes, from where the cursor of the page before it stopped.
func listNotes(_ context.Context, _ *client, request resourcev2.EnumerateRequest) (resourcev2.SourcePage, error) {
	start := 0
	if request.Cursor != nil {
		at, err := strconv.Atoi(*request.Cursor)
		if err != nil || at < 0 || at > len(notes) {
			return resourcev2.SourcePage{}, resourcev2.NewError("INVALID_REQUEST", "The list cannot go on from there.")
		}
		start = at
	}
	end := len(notes)
	var next *string
	if size := int(request.PageSize); size > 0 && end-start > size {
		end = start + size
		cursor := strconv.Itoa(end)
		next = &cursor
	}
	records := make([]resourcev2.Record, 0, end-start)
	for _, n := range notes[start:end] {
		records = append(records, record(request.Target.Authority, n))
	}
	total := strconv.Itoa(len(notes))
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
