package action_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
)

func TestAPreviewCarriesTheRevisionItWasMadeFor(t *testing.T) {
	in := action.Preview{Revision: strings.Repeat("r", action.MaxRevisionBytes)}
	require.NoError(t, in.Validate())
	raw, err := json.Marshal(in)
	require.NoError(t, err)
	var out action.Preview
	require.NoError(t, json.Unmarshal(raw, &out))
	require.Equal(t, in.Revision, out.Revision)

	// A preview with no revision is written as it was before there was one.
	raw, err = json.Marshal(action.Preview{})
	require.NoError(t, err)
	//nolint:testifylint // The bytes, and not only their meaning, are what must not change.
	require.Equal(t, []byte(`{"changes":[],"warnings":[],"blockers":[]}`), raw)
}

func TestARevisionOfAPreviewIsBounded(t *testing.T) {
	for name, revision := range map[string]string{
		"too long": strings.Repeat("r", action.MaxRevisionBytes+1), "a control character": "a\nb",
		"not text": "a\xff",
	} {
		t.Run(name, func(t *testing.T) {
			require.Error(t, action.Preview{Revision: revision}.Validate())
			_, err := json.Marshal(action.Preview{Revision: revision})
			require.Error(t, err)
		})
	}
	for name, member := range map[string]string{
		"empty": `""`, "null": "null", "a number": "4",
		"too long": `"` + strings.Repeat("r", action.MaxRevisionBytes+1) + `"`,
	} {
		t.Run("decoded "+name, func(t *testing.T) {
			var out action.Preview
			require.Error(t, json.Unmarshal(
				[]byte(`{"changes":[],"warnings":[],"blockers":[],"revision":`+member+`}`), &out))
		})
	}
}
