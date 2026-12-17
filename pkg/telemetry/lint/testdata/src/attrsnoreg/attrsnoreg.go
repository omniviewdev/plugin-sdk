// Without a registry only variable and sensitive keys are reported.
package attrsnoreg

import "go.opentelemetry.io/otel/attribute"

func f(k string) []attribute.KeyValue {
	return []attribute.KeyValue{
		attribute.Int("items", 3),
		attribute.String("pod.name", "x"), // want `sensitive-key: attribute key "pod.name" looks like a raw object or user-chosen name`
		attribute.String(k, "x"),          // want `variable-key`
	}
}

func g() {} /* want `telemetrylint:ignore needs a category and a reason` */ //telemetrylint:ignore variable-key
