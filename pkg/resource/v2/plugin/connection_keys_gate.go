package plugin

import (
	"context"
	"slices"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

// A host that predates a member of a connection refuses a connection that has it: it decodes a connection strictly,
// and a list that it refuses is every connection of the plugin. A plugin therefore sends the keys, the sign-in, the
// former ids and the Target of a connection only on calls that announce the trait of each, on every path that carries
// a connection:
// the lifecycle calls (a connection, a list of them, the status of one), and the ancillary calls that list, update or
// watch connections. What it does not send, it does not rewrite: the plugin's own connections keep what they hold.

// connectionForHost validates the provider's complete result before projecting it for the caller. An older host
// must not mask a malformed member on any lifecycle or ancillary path.
func connectionForHost(ctx context.Context, value any) (any, error) {
	if err := resourcev2.ValidateMetadata(value); err != nil {
		return nil, err
	}
	reads := connectionMembers{
		keys: announcesConnectionKeys(ctx), signIn: announcesConnectionSignIn(ctx),
		formerIDs: announcesConnectionFormerIDs(ctx), target: announcesFeature(ctx, resourcev2.FeatureConnectionTarget),
	}
	if reads != (connectionMembers{keys: true, signIn: true, formerIDs: true, target: true}) {
		value = reads.of(value)
	}
	return value, nil
}

// connectionMembers is which of the optional members of a connection the caller reads.
type connectionMembers struct{ keys, signIn, formerIDs, target bool }

// lacks reports whether c holds a member that the caller does not read.
func (m connectionMembers) lacks(c *types.Connection) bool {
	return !m.keys && len(c.Keys) != 0 || !m.signIn && len(c.SignIn) != 0 ||
		!m.formerIDs && len(c.FormerIDs) != 0 || !m.target && c.Target != ""
}

func (m connectionMembers) trim(c *types.Connection) {
	if !m.keys {
		c.Keys = nil
	}
	if !m.signIn {
		c.SignIn = nil
	}
	if !m.formerIDs {
		c.FormerIDs = nil
	}
	if !m.target {
		c.Target = ""
	}
}

// forPlugin is what a plugin is sent of a connection, and given by its server: the keys, which it may have written
// itself, and neither the sign-in, the former ids nor the Target, which a host never writes.
func forPlugin() connectionMembers {
	return connectionMembers{keys: true, signIn: false, formerIDs: false, target: false}
}

// of removes what the caller does not read from a connection, a list of connections, or the status of a connection.
// Any other value holds no connection and is returned as it is, as is one that holds nothing to remove.
func (m connectionMembers) of(value any) any {
	switch v := value.(type) {
	case types.Connection:
		m.trim(&v)
		return v
	case []types.Connection:
		return m.list(v)
	case types.ConnectionStatus:
		if v.Connection != nil && m.lacks(v.Connection) {
			connection := *v.Connection
			m.trim(&connection)
			v.Connection = &connection
		}
		return v
	}
	return value
}

// list returns the list as it is when no connection holds what the caller does not read, and otherwise a copy of it
// whose connections hold none of it.
func (m connectionMembers) list(list []types.Connection) []types.Connection {
	for i := range list {
		if !m.lacks(&list[i]) {
			continue
		}
		out := slices.Clone(list)
		for j := i; j < len(out); j++ {
			m.trim(&out[j])
		}
		return out
	}
	return list
}
