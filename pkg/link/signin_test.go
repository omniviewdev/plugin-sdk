package link_test

import (
	"encoding/json"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/link"
	"github.com/omniviewdev/plugin-sdk/pkg/types"
)

func signIn() link.SignIn {
	return link.SignIn{
		Kind: link.KindAWSProfile, Value: "prod@0011223344556677",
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
		"a parameter name with capitals":   {parameters("Role", "v"), "parameters"},
		"a parameter name with a dot":      {parameters("a.b", "v"), "parameters"},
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
	dir := t.TempDir()
	path := filepath.Join(dir, ".aws", "config")
	value, ok := link.ProfileValue("prod", path)
	require.True(t, ok)
	require.Regexp(t, `^prod@[0-9a-f]{16}$`, value)
	separator := string(filepath.Separator)
	same, _ := link.ProfileValue("prod", dir+separator+".aws"+separator+separator+"."+separator+"config")
	require.Equal(t, value, same)
	other, _ := link.ProfileValue("prod", filepath.Join(dir, "other", "config"))
	require.NotEqual(t, value, other)
	for name, c := range map[string][2]string{
		"a home shorthand":    {"prod", "~/.aws/config"},
		"a relative path":     {"prod", "aws/config"},
		"no path":             {"prod", ""},
		"no name":             {"", path},
		"a name of two words": {"my prod", path},
		"a name too long":     {strings.Repeat("n", 4096), path},
		"a zero width space":  {"pr\u200bod", path},
		"a right to left":     {"pr\u202eod", path},
		"a line separator":    {"pr\u2028od", path},
	} {
		_, accepted := link.ProfileValue(c[0], c[1])
		require.False(t, accepted, name)
	}
}

// One refused sign-in refuses every connection of a plugin, so what ProfileValue gives is always accepted.
func TestEveryProfileValueIsAValueASignInMayHold(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config")
	for r := range rune(0x3000) {
		value, ok := link.ProfileValue("p"+string(r)+"d", path)
		if !ok {
			continue
		}
		require.NoError(t, link.ValidateSignIns([]link.SignIn{{Kind: link.KindAWSProfile, Value: value}}), "%U", r)
	}
}

// A value is held in the form its kind gives it, so that what a form drops, such as a query with a token, is not kept.
func TestASignInValueIsInItsNormalForm(t *testing.T) {
	origin := "https://host.example/path?token=c4n4ry"
	err := link.ValidateSignIns([]link.SignIn{{Kind: link.KindHTTPOrigin, Value: origin}})
	require.ErrorIs(t, err, link.ErrInvalid)
	require.ErrorContains(t, err, "value")
	require.NotContains(t, err.Error(), "c4n4ry")
}

// The bounds hold before the entries are made, however a connection is decoded.
func TestSignInBoundsHoldWhileAConnectionIsDecoded(t *testing.T) {
	parameters := make([]string, link.MaxSignInParameters+1)
	for i := range parameters {
		parameters[i] = `"p` + strconv.Itoa(i) + `":"v"`
	}
	for name, body := range map[string]string{
		"entries":    `{"signIn":[` + strings.Repeat("{},", 4096) + `{}]}`,
		"parameters": `{"signIn":[{"parameters":{` + strings.Join(parameters, ",") + `}}]}`,
		"a member":   `{"signIn":[{"other":1}]}`,
	} {
		var connection types.Connection
		//nolint:musttag // types.Connection owns its established wire field names.
		require.ErrorContains(t, json.Unmarshal([]byte(body), &connection), "sign-in", name)
		require.Empty(t, connection.SignIn, name)
	}
}

// No string of a sign-in is made that is longer than any bound allows, and no member is read twice: not a second one,
// and not one that differs from a member only in case.
func TestASignInMemberIsBoundedAndReadOnce(t *testing.T) {
	long := strings.Repeat("c", 1<<20)
	for name, body := range map[string]string{
		"a long parameter":             `{"signIn":[{"parameters":{"role":"` + long + `"}}]}`,
		"a long parameter name":        `{"signIn":[{"parameters":{"` + long + `":"v"}}]}`,
		"a long value":                 `{"signIn":[{"value":"` + long + `"}]}`,
		"a long kind":                  `{"signIn":[{"kind":"` + long + `"}]}`,
		"a second parameters":          `{"signIn":[{"parameters":{"role":"a"},"Parameters":{"role":"b"}}]}`,
		"the same member twice":        `{"signIn":[{"value":"a","value":"b"}]}`,
		"a member in another case":     `{"signIn":[{"Value":"a"}]}`,
		"the same parameter twice":     `{"signIn":[{"parameters":{"role":"a","role":"b"}}]}`,
		"an entry that is not one":     `{"signIn":[null]}`,
		"parameters that are not text": `{"signIn":[{"parameters":{"role":1}}]}`,
	} {
		var connection types.Connection
		//nolint:musttag // types.Connection owns its established wire field names.
		err := json.Unmarshal([]byte(body), &connection)
		require.ErrorIs(t, err, link.ErrInvalid, name)
		require.Empty(t, connection.SignIn, name)
	}
	whole, err := json.Marshal(link.SignIns{signIn()})
	require.NoError(t, err)
	var read link.SignIns
	require.NoError(t, json.Unmarshal(whole, &read))
	require.Equal(t, link.SignIns{signIn()}, read)
}
