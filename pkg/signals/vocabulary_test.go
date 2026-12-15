package signals_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
)

// words are the words of a vocabulary as the wire and the kit's generated file hold them, in code order. A list is only
// appended to, so these are the codes that every released reader of a frame knows.
type words struct {
	name  string
	list  []string
	code  func(string) int
	fresh func() []string
	from  func(int) string
	// change changes the first word of the list that the list function returns.
	change func()
}

// changing returns a function that changes the first word of the list that list returns.
func changing[W ~string](list func() []W) func() {
	return func() { list()[0] = "changed" }
}

func vocabularies() []words {
	return []words{
		{
			name:   "kinds",
			list:   []string{"series", "numeric", "logs", "events"},
			code:   func(w string) int { return signals.Kind(w).Code() },
			fresh:  func() []string { return stringsOf(signals.Kinds()) },
			from:   func(c int) string { return string(signals.KindFromCode(c)) },
			change: changing(signals.Kinds),
		},
		{
			name:   "field types",
			list:   []string{"time", "number", "int", "string", "bool", "enum", "subject", "source"},
			code:   func(w string) int { return signals.FieldType(w).Code() },
			fresh:  func() []string { return stringsOf(signals.FieldTypes()) },
			from:   func(c int) string { return string(signals.FieldTypeFromCode(c)) },
			change: changing(signals.FieldTypes),
		},
		{
			name: "statuses",
			list: []string{
				"ok", "missing", "unsupported", "denied", "invalid_context", "invalid_mapping", "ambiguous", "failed",
			},
			code:   func(w string) int { return signals.Status(w).Code() },
			fresh:  func() []string { return stringsOf(signals.Statuses()) },
			from:   func(c int) string { return string(signals.StatusFromCode(c)) },
			change: changing(signals.Statuses),
		},
		{
			name:   "identity scopes",
			list:   []string{"incarnation", "name"},
			code:   func(w string) int { return signals.IdentityScope(w).Code() },
			fresh:  func() []string { return stringsOf(signals.IdentityScopes()) },
			from:   func(c int) string { return string(signals.IdentityScopeFromCode(c)) },
			change: changing(signals.IdentityScopes),
		},
		{
			name:   "causes",
			list:   []string{"rows", "bytes", "budget", "utf8", "clockSkew"},
			code:   func(w string) int { return signals.Cause(w).Code() },
			fresh:  func() []string { return stringsOf(signals.Causes()) },
			from:   func(c int) string { return string(signals.CauseFromCode(c)) },
			change: changing(signals.Causes),
		},
		{
			name:   "log origins",
			list:   []string{"current", "previous", "system"},
			code:   func(w string) int { return signals.LogOrigin(w).Code() },
			fresh:  func() []string { return stringsOf(signals.LogOrigins()) },
			from:   func(c int) string { return string(signals.LogOriginFromCode(c)) },
			change: changing(signals.LogOrigins),
		},
	}
}

func stringsOf[W ~string](list []W) []string {
	out := make([]string, len(list))
	for i, word := range list {
		out[i] = string(word)
	}
	return out
}

func TestVocabulariesAreTheListsInCodeOrder(t *testing.T) {
	for _, vocabulary := range vocabularies() {
		t.Run(vocabulary.name, func(t *testing.T) {
			require.Equal(t, vocabulary.list, vocabulary.fresh())
			for i, word := range vocabulary.list {
				require.Equal(t, i+1, vocabulary.code(word), "the code of %s is its 1-based position", word)
				require.Equal(t, word, vocabulary.from(i+1))
			}
		})
	}
}

func TestZeroAndUnknownTextAreUnknown(t *testing.T) {
	for _, vocabulary := range vocabularies() {
		t.Run(vocabulary.name, func(t *testing.T) {
			for _, text := range []string{"", " ", "unknown", "OK", "Series", "ok ", "clockskew", "1"} {
				if !contains(vocabulary.list, text) {
					require.Zero(t, vocabulary.code(text), "%q has no code", text)
				}
			}
			for _, code := range []int{-1, 0, len(vocabulary.list) + 1, 1 << 20} {
				require.Empty(t, vocabulary.from(code), "code %d has no word", code)
			}
		})
	}
}

func contains(list []string, text string) bool {
	for _, item := range list {
		if item == text {
			return true
		}
	}
	return false
}

// A caller may keep and change what a list function returns, so the next caller must not see the change.
func TestListsAreFresh(t *testing.T) {
	for _, vocabulary := range vocabularies() {
		t.Run(vocabulary.name, func(t *testing.T) {
			vocabulary.change()
			require.Equal(t, vocabulary.list, vocabulary.fresh())
		})
	}
	rules := signals.Rules()
	rules[0] = ""
	require.Equal(t, signals.RuleVersion, signals.Rules()[0])
}

// A reader that has no vocabulary tells a numeric row that has a value by its status code: it is 1 exactly when the
// status is ok.
func TestTheStatusOKIsTheFirstCode(t *testing.T) {
	require.Equal(t, 1, signals.StatusOK.Code(), "a numeric row is ok exactly when its status code is 1")
}

func TestEveryRuleIsListedOnce(t *testing.T) {
	seen := make(map[signals.Rule]bool)
	for _, rule := range signals.Rules() {
		require.NotEmpty(t, rule)
		require.False(t, seen[rule], "%s is listed twice", rule)
		seen[rule] = true
	}
}
