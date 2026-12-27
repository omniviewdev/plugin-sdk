package action

import (
	"errors"
	"slices"
)

// Selection is how many objects a person may choose for an action that accepts them.
type Selection string

const (
	// SelectOne takes one object: two chosen rows do not offer the action.
	SelectOne Selection = "one"
	// SelectMany takes every chosen object, each of an accepted type.
	SelectMany Selection = "many"
)

// MaxAcceptedTypes is the most types one action accepts.
const MaxAcceptedTypes = 8

// Accepts declares that an action runs on objects a person chose, of the plugin that
// ConnectionOwner names, and that the plugin plans it: it answers which of them it would
// change and how, a person says yes to that, and the host writes exactly that. The action
// has no run of its own. It needs connection scope and a ConnectionOwner, an effect that
// writes, and no stream, preview, bulk or availability. A plugin sends it only to a host
// that announced resource/v2.FeatureActionPlan; any other host is not offered the action.
type Accepts struct {
	// Types are 1 to 8 exact types of the owner, each once.
	Types []string `json:"types"`
	// Selection is SelectOne or SelectMany. There is no default.
	Selection Selection `json:"selection"`
}

// Takes reports whether an object of typ may be chosen for the action.
func (a Accepts) Takes(typ string) bool { return slices.Contains(a.Types, typ) }

// validateAccepts holds a descriptor that accepts objects to what a planned action may be.
func validateAccepts(d *Descriptor) error {
	switch {
	case d.ConnectionOwner == "" || d.Scope != ScopeConnection:
		return errors.New("an action that accepts objects needs a connection owner and connection scope")
	case d.Effect != EffectWrite && d.Effect != EffectDestructive:
		return errors.New("an action that accepts objects writes or destroys")
	case d.Streaming || d.Preview != "" || d.Bulk || d.Availability != nil:
		return errors.New("an action that accepts objects cannot stream, preview, be bulk or declare availability")
	case d.Accepts.Selection != SelectOne && d.Accepts.Selection != SelectMany:
		return errors.New("an action that accepts objects says whether it takes one or many")
	case len(d.Accepts.Types) == 0 || len(d.Accepts.Types) > MaxAcceptedTypes:
		return errors.New("an action accepts 1 to 8 types")
	}
	for i, typ := range d.Accepts.Types {
		if typ == "" || len(typ) > 256 || !plainPreviewText(typ) || slices.Contains(d.Accepts.Types[:i], typ) {
			return errors.New("an accepted type is plain text of 1 to 256 bytes, each type once")
		}
	}
	return nil
}
