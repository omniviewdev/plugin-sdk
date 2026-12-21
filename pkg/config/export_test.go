package config

import "github.com/omniviewdev/plugin-sdk/internal/manifestschema"

// RetiredThemeBranding is the sentence for the retired theme key.
const RetiredThemeBranding = retiredThemeBranding

// ManifestKeys exposes the key table to the external tests.
func ManifestKeys() *manifestschema.Table { return manifestKeys() }
