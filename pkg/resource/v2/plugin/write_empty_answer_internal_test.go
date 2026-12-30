package plugin

import (
	"testing"

	"github.com/stretchr/testify/require"

	resourcepb "github.com/omniviewdev/plugin-sdk/proto/resource/v2"
)

// RunAnswer has exactly one of the three. What says none is an error, also when the arm of a pause is there and empty.
func TestAnAnswerThatSaysNothingIsAnError(t *testing.T) {
	for name, p := range map[string]*resourcepb.RunAnswer{
		"no answer":     (&resourcepb.ObserveRunResponse{}).GetAnswer(),
		"no arm":        {},
		"an empty word": {Answer: &resourcepb.RunAnswer_Paused{}},
	} {
		t.Run(name, func(t *testing.T) {
			a, err := answerOf(p)
			require.Error(t, err, "report %v, refused %v, paused %q", a.Report, a.Refused, a.Paused)
		})
	}
}
