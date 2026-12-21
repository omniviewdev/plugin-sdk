package lifecycle

import (
	"errors"

	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

// validateCapabilities admits the capability names a plugin announces: each is on the capability list. A plugin that
// registers a transport under another name, such as "tools" after its lane was deleted, must not tell a host that it
// provides it, so the lifecycle service refuses to register and the plugin does not start. The sentence names no
// value: the name came from the plugin's own code and the host shows the sentence.
func validateCapabilities(names []string) error {
	for _, name := range names {
		if _, ok := capability.Parse(name); !ok {
			return errors.New("unknown capability registered by the plugin")
		}
	}
	return nil
}
