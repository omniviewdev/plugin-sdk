package plugin

import (
	"context"
	"slices"

	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// A host that predates the keys of a connection refuses a connection with a member it does not know: it decodes a
// connection strictly, and a list that it refuses is every connection of the plugin. A plugin therefore sends the
// keys of a connection only on calls that announce FeatureConnectionKeys, on every path that carries a connection: the
// lifecycle calls (a connection, a list of them, the status of one), and the ancillary calls that list, update or
// watch connections. What it does not send, it does not rewrite: the plugin's own connections keep their keys.

// withoutConnectionKeys removes the keys from a result of a lifecycle call: a connection, a list of connections, or
// the status of a connection. Any other value holds no connection and is returned as it is.
func withoutConnectionKeys(value any) any {
	switch v := value.(type) {
	case types.Connection:
		v.Keys = nil
		return v
	case []types.Connection:
		return connectionsWithoutKeys(v)
	case types.ConnectionStatus:
		if v.Connection != nil && len(v.Connection.Keys) != 0 {
			connection := *v.Connection
			connection.Keys = nil
			v.Connection = &connection
		}
		return v
	}
	return value
}

// connectionsWithoutKeys returns the list as it is when no connection holds keys, and otherwise a copy of it whose
// connections hold none.
func connectionsWithoutKeys(list []types.Connection) []types.Connection {
	for i := range list {
		if len(list[i].Keys) == 0 {
			continue
		}
		out := slices.Clone(list)
		for j := i; j < len(out); j++ {
			out[j].Keys = nil
		}
		return out
	}
	return list
}

// connectionsFor returns the connections as the caller of ctx may read them: with their keys when it announced
// FeatureConnectionKeys, and without them when it did not.
func connectionsFor(ctx context.Context, list []types.Connection) []types.Connection {
	if announcesConnectionKeys(ctx) {
		return list
	}
	return connectionsWithoutKeys(list)
}

// connectionFor is connectionsFor for one connection.
func connectionFor(ctx context.Context, connection types.Connection) types.Connection {
	if !announcesConnectionKeys(ctx) {
		connection.Keys = nil
	}
	return connection
}
