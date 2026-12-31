package plugin

import (
	"testing"

	"github.com/stretchr/testify/require"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// Over the wire: the begin did not know how it ended, and the look finds that it was there already.
func TestALookThatFindsASuccessEndsTheRun(t *testing.T) {
	looks := 0
	look, _ := testRun(
		t,
		testEnd(resourcev2.Unknown, resourcev2.EffectUnknown, resourcev2.RunFacts{}),
		func(int) resourcev2.RunReport {
			looks++
			return testEnd(resourcev2.Succeeded, resourcev2.EffectNone, resourcev2.RunFacts{Complete: true})
		},
	)
	for range 3 {
		if end := look().End; end.Outcome != resourcev2.Succeeded {
			t.Errorf("the look said succeeded/none, and the host hears %v", end)
		}
	}
	require.Equal(t, 1, looks, "a complete success is asked again")
}

// A plugin can answer every look with one report that it keeps. The SDK fills in its own copy.
func TestAReportOfThePluginIsNotWrittenTo(t *testing.T) {
	kept := resourcev2.CannotTell(resourcev2.RunObject{
		Reference: &resourcev2.ResourceReference{Address: resourcev2.ResourceAddress{ID: "a"}},
	})
	look, _ := testRun(t, testEnd(resourcev2.Unknown, resourcev2.EffectUnknown, resourcev2.RunFacts{}),
		func(int) resourcev2.RunReport { return kept })
	look()
	require.Empty(t, kept.Cannot.Seen[0].Label)
	require.Empty(t, kept.Cannot.Seen[0].Reference.Address.Provider)
}
