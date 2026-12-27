package contract

import (
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// DescribeFormat is the format name of the document that a plugin binary prints of itself, as
// schema/contract/describe/v1.json spells it.
const DescribeFormat = "omniview.plugin-describe/v1"

const (
	// MaxDescribeBytes bounds a describe document before it is read.
	MaxDescribeBytes = 64 << 10

	maxDescribedCapabilities = 64
	maxDescribedTraits       = 256
	maxDescribedActions      = 256
	maxDescribedParams       = 64
	maxDescribedName         = 256
)

// DescribeTraits are the traits a binary states, by the surface that has them.
type DescribeTraits struct {
	Resource []string `json:"resource"`
}

// Describe is what a plugin binary registered: its id, the capabilities it serves and the traits of its resource
// provider.
type Describe struct {
	Format       string         `json:"format"`
	ID           string         `json:"id"`
	Capabilities []string       `json:"capabilities"`
	Traits       DescribeTraits `json:"traits"`
	// Actions are the actions of the plugin's own connections that it declares. It is absent where the reader did not
	// ask for them and from an SDK that does not list them: a document is read strictly, so a reader is only sent what
	// it asked for.
	Actions *[]DescribedAction `json:"actions,omitempty"`
	// ActionsUnlisted says, in place of Actions, that the SDK was asked and cannot list them.
	ActionsUnlisted bool `json:"actionsUnlisted,omitempty"`
}

// DescribedAction is one declared action: its id and the parameters it takes. Text are those of Params that are
// strings, which are the ones a host can fill.
type DescribedAction struct {
	ID       string   `json:"id"`
	Params   []string `json:"params"`
	Text     []string `json:"text"`
	Required []string `json:"required"`
	// Accepts are the types of the owner's objects that a planned action runs on, and Selection whether it takes "one" or
	// "many". Both are absent from any other action.
	Accepts   []string `json:"accepts,omitempty"`
	Selection string   `json:"selection,omitempty"`
}

// ParseDescribe reads a describe document, which a binary that is not trusted printed: through MaxDescribeBytes, with
// the exact member names, every one there and none null, bounded lists, and each name once. The errors are fixed
// sentences that hold none of the document.
func ParseDescribe(data []byte) (Describe, error) {
	var described Describe
	if err := decodeStrict(data, &described, MaxDescribeBytes); err != nil {
		return Describe{}, err
	}
	switch {
	case described.Format != DescribeFormat:
		return Describe{}, invalid("the document is not of the plugin describe format")
	case !validPluginID(described.ID):
		return Describe{}, invalid("the plugin id is not fit")
	case !distinctNames(described.Capabilities):
		return Describe{}, invalid("a capability is not a name, or is there twice")
	case !distinctNames(described.Traits.Resource):
		return Describe{}, invalid("a trait is not a name, or is there twice")
	case described.Actions != nil && (described.ActionsUnlisted || !describedActions(*described.Actions)):
		return Describe{}, invalid("an action or a parameter of one is not a name, or is there twice")
	}
	return described, nil
}

// MarshalDescribe writes a describe document: two-space indentation, a final newline, and an empty list as []. It
// refuses what ParseDescribe would refuse.
func MarshalDescribe(described Describe) ([]byte, error) {
	if described.Capabilities == nil {
		described.Capabilities = []string{}
	}
	if described.Traits.Resource == nil {
		described.Traits.Resource = []string{}
	}
	if described.Actions != nil {
		actions := slices.Clone(*described.Actions)
		for i := range actions {
			a := &actions[i]
			for _, list := range []*[]string{&a.Params, &a.Text, &a.Required} {
				if *list == nil {
					*list = []string{}
				}
			}
		}
		if actions == nil {
			actions = []DescribedAction{}
		}
		described.Actions = &actions
	}
	data, err := marshal(described)
	if err != nil {
		return nil, err
	}
	if _, err = ParseDescribe(data); err != nil {
		return nil, err
	}
	return data, nil
}

// describedActions is whether the actions and their parameters are fit to be shown, each there once.
func describedActions(actions []DescribedAction) bool {
	if len(actions) > maxDescribedActions {
		return false
	}
	ids := make(map[string]bool, len(actions))
	for _, a := range actions {
		if !declaredName(a.ID) || ids[a.ID] {
			return false
		}
		ids[a.ID] = true
		for _, list := range [][]string{a.Params, a.Text, a.Required} {
			if !declaredNames(list) {
				return false
			}
		}
		if slices.ContainsFunc(a.Text, func(name string) bool { return !slices.Contains(a.Params, name) }) {
			return false
		}
		if (a.Accepts == nil) != (a.Selection == "") || a.Accepts != nil &&
			(a.Selection != "one" && a.Selection != "many" || len(a.Accepts) == 0 || !declaredNames(a.Accepts)) {
			return false
		}
	}
	return true
}

// declaredName is whether the id of an action or the name of a parameter can be shown: an SDK takes any text for one.
func declaredName(name string) bool {
	return name != "" && len(name) <= maxDescribedName && utf8.ValidString(name) &&
		strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) < 0
}

// declaredNames is whether each can be shown, and none is there twice.
func declaredNames(names []string) bool {
	unfit := func(name string) bool { return !declaredName(name) }
	if len(names) > maxDescribedParams || slices.ContainsFunc(names, unfit) {
		return false
	}
	sorted := slices.Clone(names)
	slices.Sort(sorted)
	return len(slices.Compact(sorted)) == len(names)
}

// distinctNames is whether each is a name of the characters of a capability or a trait, and none is there twice.
func distinctNames(names []string) bool {
	for _, name := range names {
		if !validCapability(name) {
			return false
		}
	}
	sorted := slices.Clone(names)
	slices.Sort(sorted)
	return len(slices.Compact(sorted)) == len(names)
}
