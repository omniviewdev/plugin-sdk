// Package indirect decodes into a type that holds a manifest without importing
// pkg/config itself. TestOnlyLoadDecodesPluginMeta must still find it.
package indirect

import (
	"encoding/json"

	"github.com/omniviewdev/plugin-sdk/pkg/config/testdata/decodeviolation"
)

func ThroughAnotherPackage(data []byte) error {
	var info decodeviolation.Info
	return json.Unmarshal(data, &info)
}
