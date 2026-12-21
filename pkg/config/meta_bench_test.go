package config_test

import (
	"fmt"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
)

func benchLoad(b *testing.B, manifest string) {
	b.Helper()
	b.ReportAllocs()
	for range b.N {
		var meta config.PluginMeta
		if err := meta.Load(strings.NewReader(manifest)); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkLoadManifest(b *testing.B) {
	const small = `id: acme-widgets
version: 1.2.3
name: Widgets
icon: Widgets
icon_url: assets/icon.svg
description: Inspect widgets and their deployments.
repository: https://acme.test/widgets
website: https://acme.test
category: cloud
license: Apache-2.0
author:
  name: Ada
  email: ada@acme.test
  url: https://acme.test
maintainers:
  - name: Bo
    email: bo@acme.test
tags:
  - widgets
  - orchestration
  - cloud
capabilities:
  - ui
  - resource
  - exec
  - log
  - metric
exports:
  connections:
    operations: [catalog, get, enumerate, update]
    resource_types:
      - "widgets:deployments/*"
      - "widgets:widgets/*"
requires:
  connections:
    - plugin: acme-gadgets
      operations: [get, enumerate]
      resource_types: ["gadgets/*"]
accent:
  colors:
    primary: '#326CE5'
    secondary: '#445566'
telemetry:
  registry: telemetry/registry.yaml
  ui:
    spans:
      - name: widgets.open
        attributes:
          - key: plugin.kind
            type: enum
            values: [deployment, widget]
    events:
      - name: widgets.shown
components:
  resource:
    - name: overview
      plugin: acme-widgets
      area: SIDEBAR
      resources: ["widgets::v1::Widget"]
      extension: Panel
`
	var large strings.Builder
	large.WriteString(small)
	for i := range 68 {
		fmt.Fprintf(&large, `    - name: details-%d
      plugin: acme-widgets
      area: SIDEBAR
      resources: ["widgets::v1::Widget%d"]
      extension: Details
`, i, i)
	}
	b.Run("60 lines", func(b *testing.B) { benchLoad(b, small) })
	b.Run("400 lines", func(b *testing.B) { benchLoad(b, large.String()) })
}
