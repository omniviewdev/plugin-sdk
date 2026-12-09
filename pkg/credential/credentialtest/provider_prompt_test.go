package credentialtest //nolint:testpackage // Match a scripted form against the one a plugin sent, without a mount.

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

func TestScriptedFormMatchesWhateverTheAbsenceOfChoicesIsCalled(t *testing.T) {
	sent := credential.FormPrompt{Fields: []credential.Field{{Name: "code", Required: true}}}
	for name, scripted := range map[string]credential.Field{
		"no choices":    {Name: "code", Required: true},
		"empty choices": {Name: "code", Required: true, Choices: []credential.Choice{}},
	} {
		t.Run(name, func(t *testing.T) {
			kind, ok := matchPrompt(sent, credential.FormPrompt{Fields: []credential.Field{scripted}})
			require.True(t, ok)
			require.Equal(t, credential.KindFormMFA, kind)
		})
	}
}

func TestScriptedFormStillDiffersByAnyMember(t *testing.T) {
	sent := credential.FormPrompt{Fields: []credential.Field{{Name: "code", Required: true}}}
	for name, scripted := range map[string]credential.Field{
		"another name":     {Name: "pin", Required: true},
		"required dropped": {Name: "code"},
		"another format":   {Name: "code", Required: true, Format: credential.FormatText},
		"choices":          {Name: "code", Required: true, Choices: []credential.Choice{{Value: "1", Label: "One"}}},
		"a label":          {Name: "code", Required: true, Label: "Code"},
	} {
		t.Run(name, func(t *testing.T) {
			_, ok := matchPrompt(sent, credential.FormPrompt{Fields: []credential.Field{scripted}})
			require.False(t, ok)
		})
	}
}
