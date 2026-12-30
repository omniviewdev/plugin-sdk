package main

import (
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// Every pair of words has a sentence, and no two that differ read the same.
func TestEveryEndHasItsOwnWords(t *testing.T) {
	seen := map[string]string{}
	outcomes := []resourcev2.Outcome{
		resourcev2.Succeeded, resourcev2.Failed, resourcev2.Refused, resourcev2.Unknown, "of the future",
	}
	effects := []resourcev2.Effect{
		resourcev2.EffectNone, resourcev2.EffectSome, resourcev2.EffectAll, resourcev2.EffectUnknown, "of the future",
	}
	for _, o := range outcomes {
		for _, e := range effects {
			if o == resourcev2.Refused && e != resourcev2.EffectNone {
				continue // A host makes this end by itself.
			}
			said := words(o, e, false, "")
			var pair string
			if o == resourcev2.Refused {
				pair = "refused"
			} else {
				a, b := resourcev2.LegalEnd(o, e)
				pair = string(a) + "/" + string(b)
				if a == resourcev2.Succeeded {
					require.Equal(t, resourcev2.Succeeded, o, "a success was made up")
				}
			}
			require.NotEmpty(t, said)
			if other, twice := seen[said]; twice {
				require.Equal(t, other, pair, said)
			}
			seen[said] = pair
		}
	}
	require.Len(t, seen, 10)
}
