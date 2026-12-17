package registry

import _ "embed"

// StarterYAML is the starter registry: the resource attributes, shared
// vocabularies, spans, metrics and events of the architecture contract
// (sections 4 to 7). Tests and tools load it without a path; the host keeps
// its own copy as telemetry/registry.yaml.
//
//go:embed starter.yaml
var StarterYAML []byte
