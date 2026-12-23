package contract_test

import (
	"regexp"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/credential/protocol"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// The spelling rule of the package documentation, under "Trait names".
func TestTraitSpelling(t *testing.T) {
	camel := regexp.MustCompile(`^[a-z]+([A-Z][a-z0-9]*)*$`)
	for _, trait := range resourcev2.KnownFeatures() {
		if !camel.MatchString(string(trait)) {
			t.Errorf("resource feature %q is not camelCase", trait)
		}
	}
	versioned := regexp.MustCompile(`^credential\.[a-z]+(-[a-z]+)*\.v[1-9][0-9]*$`)
	for _, trait := range protocol.KnownFeatures() {
		if !versioned.MatchString(string(trait)) {
			t.Errorf("credential feature %q is not credential.<name>.v<N>", trait)
		}
	}
}
