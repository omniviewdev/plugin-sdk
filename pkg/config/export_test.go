package config

import "github.com/omniviewdev/plugin-sdk/internal/manifestschema"

// ManifestKeys exposes the key table to the external tests.
func ManifestKeys() *manifestschema.Table { return manifestKeys() }
