package action_test

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/action"
)

func BenchmarkValidate(b *testing.B) {
	d := richDescriptor()
	b.SetBytes(int64(benchmarkDescriptorBytes(b, []action.Descriptor{d})))
	b.ReportAllocs()
	for b.Loop() {
		if err := action.Validate(d); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkDescriptorDigest(b *testing.B) {
	d := richDescriptor()
	b.SetBytes(int64(benchmarkDescriptorBytes(b, []action.Descriptor{d})))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := action.DescriptorDigest(d); err != nil {
			b.Fatal(err)
		}
	}
}

// Match the P0 synthetic restart fixture, with the newly required explicit effect.
func baselineActionCatalog(count int, tooDeep bool) []action.Descriptor {
	restart := action.Descriptor{
		ID: "restart", Label: "Restart", Scope: action.ScopeInstance, Effect: action.EffectWrite,
		ParamsSchema: &action.Schema{
			Properties: map[string]action.SchemaProperty{"reason": {Type: action.SchemaString}},
			Required:   []string{"reason"},
		},
	}
	catalog := make([]action.Descriptor, count)
	for i := range catalog {
		catalog[i] = restart
		if count > 1 {
			catalog[i].ID = "restart-" + strconv.Itoa(i)
		}
	}
	if tooDeep {
		schema := restart.ParamsSchema
		for range 65 {
			schema = &action.Schema{Properties: map[string]action.SchemaProperty{"nested": {
				Type:       action.SchemaObject,
				Properties: schema.Properties,
				Required:   schema.Required,
			}}}
		}
		catalog[count-1].ParamsSchema = schema
	}
	return catalog
}

func benchmarkDescriptorBytes(b *testing.B, catalog []action.Descriptor) int {
	b.Helper()
	var size int
	for _, descriptor := range catalog {
		raw, err := json.Marshal(descriptor)
		if err != nil {
			b.Fatal(err)
		}
		size += len(raw)
	}
	return size
}

func requireActionBaselineDepthRejection(b *testing.B, err error) {
	b.Helper()
	if !errors.Is(err, action.ErrLimit) || !strings.Contains(err.Error(), "depth") {
		b.Fatalf("want schema depth rejection, got %v", err)
	}
}

func BenchmarkActionBaselineCatalogValidation(b *testing.B) {
	for _, fixture := range []struct {
		name    string
		count   int
		tooDeep bool
	}{
		{"Single", 1, false},
		{"Catalog500", 500, false},
		{"Catalog500RejectLastDepth", 500, true},
	} {
		b.Run(fixture.name, func(b *testing.B) {
			catalog := baselineActionCatalog(fixture.count, fixture.tooDeep)
			var size int
			if fixture.tooDeep {
				requireActionBaselineDepthRejection(b, action.ValidateCatalog(catalog))
			} else {
				size = benchmarkDescriptorBytes(b, catalog)
			}
			b.ReportAllocs()
			for b.Loop() {
				if err := action.ValidateCatalog(catalog); (err != nil) != fixture.tooDeep {
					b.Fatalf("unexpected catalog validation result: %v", err)
				}
			}
			b.ReportMetric(float64(len(catalog)), "actions/op")
			if size != 0 {
				b.ReportMetric(float64(size), "fixture-json-B/op")
			}
		})
	}
}

func BenchmarkActionBaselineDescriptorDigest(b *testing.B) {
	for _, fixture := range []struct {
		name    string
		count   int
		tooDeep bool
	}{
		{"Single", 1, false},
		{"Catalog500", 500, false},
		{"RejectDepth", 1, true},
	} {
		b.Run(fixture.name, func(b *testing.B) {
			catalog := baselineActionCatalog(fixture.count, fixture.tooDeep)
			var size int
			if fixture.tooDeep {
				digest, err := action.DescriptorDigest(catalog[0])
				requireActionBaselineDepthRejection(b, err)
				if digest != "" {
					b.Fatalf("rejected descriptor produced a digest: %q", digest)
				}
			} else {
				size = benchmarkDescriptorBytes(b, catalog)
			}
			b.ReportAllocs()
			for b.Loop() {
				for _, descriptor := range catalog {
					if _, err := action.DescriptorDigest(descriptor); (err != nil) != fixture.tooDeep {
						b.Fatalf("unexpected digest result for %s: %v", descriptor.ID, err)
					}
				}
			}
			b.ReportMetric(float64(len(catalog)), "actions/op")
			if size != 0 {
				b.ReportMetric(float64(size), "fixture-json-B/op")
			}
		})
	}
}
