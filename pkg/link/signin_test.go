package link_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
)

func signIn() link.SignIn {
	value, _ := link.ProfileValue("prod", "/home/a/.aws/config")
	return link.SignIn{
		Kind: link.KindAWSProfile, Value: value,
		Parameters: map[string]string{link.ParameterCluster: "one", link.ParameterRegion: "us-east-1"},
	}
}

// Sign-in evidence is bounded, and a refusal names the place and never holds the value.
func TestSignInEvidenceIsBounded(t *testing.T) {
	require.NoError(t, link.ValidateSignIns([]link.SignIn{signIn(), signIn()}))
	many := map[string]string{}
	for i := range link.MaxSignInParameters + 1 {
		many[strings.Repeat("p", i+1)] = "v"
	}
	parameters := func(name, value string) func(s *link.SignIn) {
		return func(s *link.SignIn) { s.Parameters = map[string]string{name: value} }
	}
	valued := func(value string) func(s *link.SignIn) {
		return func(s *link.SignIn) { s.Value = value }
	}
	long := strings.Repeat("c4n4ry", 400) + "@0011223344556677"
	for name, c := range map[string]struct {
		change func(s *link.SignIn)
		names  string
	}{
		"a kind that is not a core kind":   {func(s *link.SignIn) { s.Kind = "acme.c4n4ry" }, "kind"},
		"an empty value":                   {valued(""), "value"},
		"a value its kind refuses":         {valued("c4n4ry"), "value"},
		"a value over the bound":           {valued(long), "value"},
		"too many parameters":              {func(s *link.SignIn) { s.Parameters = many }, "parameters"},
		"a parameter of two lines":         {parameters("role", "a\nc4n4ry"), "role"},
		"an empty parameter":               {parameters("role", ""), "role"},
		"a parameter over the bound":       {parameters("role", strings.Repeat("c", 2049)), "role"},
		"a parameter name that is not one": {parameters("c4n4ry\n", "v"), "parameters"},
	} {
		t.Run(name, func(t *testing.T) {
			bad := signIn()
			c.change(&bad)
			err := link.ValidateSignIns([]link.SignIn{bad})
			require.ErrorIs(t, err, link.ErrInvalid)
			require.ErrorContains(t, err, c.names)
			require.NotContains(t, err.Error(), "c4n4ry")
		})
	}
	five := []link.SignIn{signIn(), signIn(), signIn(), signIn(), signIn()}
	require.ErrorIs(t, link.ValidateSignIns(five), link.ErrInvalid)
}

// Both plugins that name a profile give one value for one file, and the value is a key of its kind as it stands.
func TestAProfileValue(t *testing.T) {
	value, ok := link.ProfileValue("prod", "/home/a/.aws/config")
	require.True(t, ok)
	require.Regexp(t, `^prod@[0-9a-f]{16}$`, value)
	same, _ := link.ProfileValue("prod", "/home/a/.aws//./config")
	require.Equal(t, value, same)
	other, _ := link.ProfileValue("prod", "/home/b/.aws/config")
	require.NotEqual(t, value, other)
	kind, core := link.Core().Lookup(link.KindAWSProfile)
	require.True(t, core)
	normalized, ok := kind.Normalize(value)
	require.True(t, ok)
	require.Equal(t, value, normalized)
	for name, c := range map[string][2]string{
		"a home shorthand":    {"prod", "~/.aws/config"},
		"a relative path":     {"prod", "aws/config"},
		"no path":             {"prod", ""},
		"no name":             {"", "/a"},
		"a name of two words": {"my prod", "/a"},
		"a name too long":     {strings.Repeat("n", 4096), "/a"},
	} {
		_, accepted := link.ProfileValue(c[0], c[1])
		require.False(t, accepted, name)
	}
}
