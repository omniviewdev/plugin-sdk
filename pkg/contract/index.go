package contract

import _ "embed" // The committed index is part of the package.

// The committed index of the SDK. It is generated from the table and the code by `go test ./internal/contractgen
// -update`, and a test fails when it differs from a fresh generation.
//
//go:embed index.json
var embeddedIndex string

// EmbeddedIndex returns the committed index document of this build.
func EmbeddedIndex() string { return embeddedIndex }
