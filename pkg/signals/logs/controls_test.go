package logs_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/signals"
	"github.com/omniviewdev/plugin-sdk/pkg/signals/logs"
)

// A provider puts what it registered for a resource in the descriptor of its logs, which the host validates.
func TestTheControlsOfAResourceGoInItsDescriptor(t *testing.T) {
	resolve := func(context.Context, logs.ResolveRequest) (*logs.ResolveResult, error) {
		return &logs.ResolveResult{}, nil
	}
	options := []signals.LogOption{{Kind: signals.LogOptionPrevious, Label: "Previous"}}
	service, err := logs.NewService(logs.ProviderOptions{Resources: map[string]logs.Resource{
		"box": {Resolve: resolve, Dimensions: []logs.Dimension{{Key: "part", Label: "Part"}}, Options: options},
	}})
	require.NoError(t, err)

	dimensions, offered := service.Controls("box")

	require.Equal(t, []signals.Dimension{{Key: "part", Label: "Part"}}, dimensions)
	require.Equal(t, options, offered)
	offered[0].Label = "changed"
	_, again := service.Controls("box")
	require.Equal(t, "Previous", again[0].Label, "the registration is not the caller's to change")
	dimensions, offered = service.Controls("other")
	require.Nil(t, dimensions)
	require.Nil(t, offered)

	descriptor := signals.Descriptor{
		ID: "logs", Kind: signals.KindLogs, Display: "Logs", Applies: signals.Applies{Connection: true},
		Source: signals.Source{PluginID: "alpha", ConnectionID: "prod", Native: true},
	}
	descriptor.Dimensions, descriptor.Options = service.Controls("box")
	require.NoError(t, descriptor.Validate())

	for name, wrong := range map[string][]signals.LogOption{
		"no kind": {{Kind: "other"}},
		"twice":   {{Kind: signals.LogOptionTail}, {Kind: signals.LogOptionTail}},
		"label":   {{Kind: signals.LogOptionTail, Label: "\x1b[31m"}},
	} {
		resources := map[string]logs.Resource{"box": {Resolve: resolve, Options: wrong}}
		_, err = logs.NewService(logs.ProviderOptions{Resources: resources})
		require.ErrorIs(t, err, logs.ErrBadOptions, name)
	}
	for _, key := range []string{"__proto__", "constructor", "prototype"} {
		resources := map[string]logs.Resource{"box": {Resolve: resolve, Dimensions: []logs.Dimension{{Key: key}}}}
		_, err = logs.NewService(logs.ProviderOptions{Resources: resources})
		require.ErrorIs(t, err, logs.ErrBadOptions, key)
	}
}
