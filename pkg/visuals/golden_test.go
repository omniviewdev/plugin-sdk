package visuals_test

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/visuals"
)

// goldenCase is one line of testdata/refusals.golden: a rule and what the host's validator did with it before the
// rule language moved here. The file is a record of that code. It is never regenerated from this package.
type goldenCase struct {
	Name    string `json:"name"`
	Context string `json:"context"` // "user" or "pack"
	Rule    string `json:"rule"`
	Message string `json:"message"` // empty when the rule is accepted
	ID      string `json:"id"`      // the id DecodeRule reports, also for a rule that does not decode
	Decoded string `json:"decoded"` // the accepted rule, encoded again
}

func TestRulesAreAcceptedAndRefusedAsTheHostDid(t *testing.T) {
	file, err := os.Open("testdata/refusals.golden")
	require.NoError(t, err)
	defer file.Close()

	decoder := json.NewDecoder(file)
	cases := 0
	for {
		var c goldenCase
		if err = decoder.Decode(&c); errors.Is(err, io.EOF) {
			break
		}
		require.NoError(t, err)
		cases++
		t.Run(c.Context+"/"+c.Name, func(t *testing.T) {
			context := visuals.RuleContext{User: c.Context == "user", Assets: nil}
			if c.Context == "pack" {
				context.Assets = map[string]visuals.Mode{"logo": visuals.ModeImage}
			}
			rule, got := visuals.DecodeRule(json.RawMessage(c.Rule))
			// An id too long to name a rule by is not kept whole.
			if len(c.ID) > visuals.MaxRuleIDBytes {
				require.Greater(t, len(rule.ID), visuals.MaxRuleIDBytes)
			} else {
				require.Equal(t, c.ID, rule.ID)
			}
			if got == nil {
				got = visuals.ValidateRule(rule, context)
			}
			if c.Message != "" {
				require.EqualError(t, got, c.Message)
				return
			}
			require.NoError(t, got)
			data, got := json.Marshal(rule)
			require.NoError(t, got)
			require.Equal(t, c.Decoded, string(data))
		})
	}
	require.NotZero(t, cases)
}
