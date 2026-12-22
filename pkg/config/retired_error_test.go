package config_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

// A manifest with a retired key that has a value is refused with an error that names the key, its line and the loader's
// sentence, so that a tool reports them without reading the message; the message is the one it always was.
func TestRetiredKeyErrorNamesTheKeyAndTheLine(t *testing.T) {
	var meta config.PluginMeta
	err := meta.Load(strings.NewReader("id: acme-widgets\ncapabilities: [resource]\ntheme:\n  colors: {primary: red}\n"))
	require.Error(t, err)

	var retired *config.RetiredKeyError
	require.ErrorAs(t, err, &retired)
	key, line, sentence := retired.RetiredKey()
	require.Equal(t, "theme", key)
	require.Equal(t, 3, line)
	want, ok := config.RetiredKey("theme")
	require.True(t, ok)
	require.Equal(t, want, sentence)
	require.Equal(t, "plugin.yaml: line 3: "+want+" (at theme)", err.Error())
}
