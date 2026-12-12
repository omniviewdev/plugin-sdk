package resourcev2

import (
	"encoding/json"
	"strconv"
	"strings"
	"testing"
)

// Match the synthetic restart fixture used by the other action baseline probes.
func actionBaselineCatalog(count int, tooDeep bool) []ActionDescriptor {
	restart := ActionDescriptor{
		ID:    "restart",
		Label: "Restart",
		Scope: ActionScopeInstance,
		ParamsSchema: &Schema{
			Properties: map[string]SchemaProperty{"reason": {Type: SchemaString}},
			Required:   []string{"reason"},
		},
	}
	catalog := make([]ActionDescriptor, count)
	for i := range catalog {
		catalog[i] = restart
		if count > 1 {
			catalog[i].ID = "restart-" + strconv.Itoa(i)
		}
	}
	if tooDeep {
		schema := restart.ParamsSchema
		for range MaxValueDepth + 1 {
			schema = &Schema{Properties: map[string]SchemaProperty{"nested": {
				Type:       SchemaObject,
				Properties: schema.Properties,
				Required:   schema.Required,
			}}}
		}
		catalog[len(catalog)-1].ParamsSchema = schema
	}
	return catalog
}

func actionBaselineDescriptorBytes(b *testing.B, catalog []ActionDescriptor) int {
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
	if ErrorCode(err) != "RESOURCE_LIMIT" || !strings.Contains(err.Error(), "action schema depth limit") {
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
			catalog := actionBaselineCatalog(fixture.count, fixture.tooDeep)
			var size int
			if fixture.tooDeep {
				requireActionBaselineDepthRejection(b, ValidateActionCatalog(catalog))
			} else {
				size = actionBaselineDescriptorBytes(b, catalog)
			}
			b.ReportAllocs()
			for b.Loop() {
				if err := ValidateActionCatalog(catalog); (err != nil) != fixture.tooDeep {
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
			catalog := actionBaselineCatalog(fixture.count, fixture.tooDeep)
			var size int
			if fixture.tooDeep {
				digest, err := ActionDescriptorDigest(catalog[0])
				requireActionBaselineDepthRejection(b, err)
				if digest != "" {
					b.Fatalf("rejected descriptor produced a digest: %q", digest)
				}
			} else {
				size = actionBaselineDescriptorBytes(b, catalog)
			}
			b.ReportAllocs()
			for b.Loop() {
				for _, descriptor := range catalog {
					if _, err := ActionDescriptorDigest(descriptor); (err != nil) != fixture.tooDeep {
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
