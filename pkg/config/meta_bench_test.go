package config_test

import (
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
	small := strictBase + "name: Widgets\nversion: 1.0.0\ndescription: Widgets.\n" +
		"maintainers:\n  - {name: Bo, email: bo@acme.test}\n"
	var large strings.Builder
	large.WriteString(strictBase)
	large.WriteString("maintainers:\n")
	for range 190 {
		large.WriteString("  - name: Bo\n    email: bo@acme.test\n")
	}
	b.Run("small", func(b *testing.B) { benchLoad(b, small) })
	b.Run("400 lines", func(b *testing.B) { benchLoad(b, large.String()) })
}
