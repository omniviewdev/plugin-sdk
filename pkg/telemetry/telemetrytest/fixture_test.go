package telemetrytest_test

import (
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/telemetry/registry"
)

const fragment = `
version: 1
resource: [service.name]
forbidden: [host.name]
attributes:
  service.name: {type: string, class: public, owner: plugin}
  omniview.outcome: {type: enum, values: [success, error], class: technical, owner: plugin}
  omniview.count_bucket: {type: int, class: technical, owner: plugin}
  k8s.pod.name: {type: string, class: local, owner: plugin}
spans:
  plugin.list:
    owner: plugin
    expires: never
    sampling: head
    attributes: [omniview.outcome]
  plugin.list.page:
    owner: plugin
    expires: never
    sampling: head
    attributes: [omniview.count_bucket]
metrics:
  omniview.plugin.requests:
    instrument: counter
    unit: "{request}"
    owner: plugin
    expires: never
    attributes: [omniview.outcome]
  omniview.plugin.latency:
    instrument: histogram
    unit: ms
    buckets: [1, 10, 100]
    owner: plugin
    expires: never
    attributes: [omniview.outcome]
events:
  plugin.warn:
    level: warn
    class: technical
    owner: plugin
    attributes: [omniview.outcome]
`

func loadFragment(t *testing.T) *registry.Registry {
	t.Helper()
	r, err := registry.Parse([]byte(fragment))
	if err != nil {
		t.Fatalf("parse fragment: %v", err)
	}
	return r
}
