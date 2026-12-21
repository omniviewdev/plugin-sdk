package resourcev2

import (
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	sdkaction "github.com/omniviewdev/plugin-sdk/pkg/action"
)

// A plugin built on this SDK is held to the limits of an author when it registers its actions, so its author sees a
// breach when the controller is built. A host that reads the same descriptors from a plugin built on an older SDK
// admits them (ValidateActionCatalogResponse keeps the limits of SDK v0.58.0).
func TestRegisteringActionsHoldsAnAuthorToTheNewLimits(t *testing.T) {
	yes := &sdkaction.Presentation{Agent: new(true)}
	longLabel := connectionDescriptor("long-label", false)
	longLabel.Label = strings.Repeat("L", 80)
	longSentence := connectionDescriptor("long-sentence", false)
	longSentence.Description = strings.Repeat("a", 309) + ". More."
	silentConnection := connectionDescriptor("silent", false)
	silentConnection.Presentation = yes
	silentPlugin := pluginDescriptor("silent", false)
	silentPlugin.Presentation = yes
	connection := controllerTarget().Route
	instance := sdkaction.Descriptor{
		ID: "scale", Label: strings.Repeat("L", 80), Scope: sdkaction.ScopeInstance, Effect: sdkaction.EffectWrite,
	}

	for name, tc := range map[string]struct {
		config  func(*Config[string])
		catalog []sdkaction.Descriptor
		route   AccessRoute
		typ     string
		refusal string
	}{
		"a long label on a connection action": {
			func(cfg *Config[string]) {
				cfg.ConnectionActions = &ConnectionActionRegistration[string]{
					Actions: []sdkaction.Descriptor{longLabel}, Action: noopAction,
				}
			}, []sdkaction.Descriptor{longLabel}, connection, "", "label is longer than 64 characters",
		},
		"a long first sentence on a connection action": {
			func(cfg *Config[string]) {
				cfg.ConnectionActions = &ConnectionActionRegistration[string]{
					Actions: []sdkaction.Descriptor{longSentence}, Action: noopAction,
				}
			}, []sdkaction.Descriptor{longSentence}, connection, "", "first sentence of the description",
		},
		"an agent connection action with no description": {
			func(cfg *Config[string]) {
				cfg.ConnectionActions = &ConnectionActionRegistration[string]{
					Actions: []sdkaction.Descriptor{silentConnection}, Action: noopAction,
				}
			}, []sdkaction.Descriptor{silentConnection}, connection, "", "agent action requires a description",
		},
		"an agent plugin action with no description": {
			func(cfg *Config[string]) {
				cfg.PluginActions = &PluginActionRegistration{
					Actions: []sdkaction.Descriptor{silentPlugin}, Action: noopPluginAction,
				}
			}, []sdkaction.Descriptor{silentPlugin}, AccessRoute{}, "", "agent action requires a description",
		},
		"a long label on an instance action": {
			func(cfg *Config[string]) {
				cfg.Registrations = []Registration[string]{{
					Type: "opaque/type", Action: noopAction, Actions: []sdkaction.Descriptor{instance},
				}}
			}, []sdkaction.Descriptor{instance}, connection, "opaque/type", "label is longer than 64 characters",
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := controllerConfig()
			cfg.Lifecycle = controllerLifecycle(&atomic.Int32{})
			tc.config(&cfg)
			_, err := NewController(cfg)
			require.ErrorContains(t, err, tc.refusal)

			require.NoError(t, ValidateActionCatalogResponse(tc.route, tc.typ, tc.catalog),
				"a host admits what an older plugin declared")
		})
	}
}
