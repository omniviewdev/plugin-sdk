package resourcev2_test

import (
	"fmt"
	"testing"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// benchScope builds a scope of n dimensions, listed in descending order so the key has to sort them.
func benchScope(n int) []resourcev2.ScopeEntry {
	scope := make([]resourcev2.ScopeEntry, n)
	for i := range scope {
		scope[i] = resourcev2.ScopeEntry{
			Dimension: fmt.Sprintf("dimension-%02d", n-i),
			Value:     fmt.Sprintf("value-%02d/segment", i),
		}
	}
	return scope
}

func benchAddress(n int) resourcev2.ResourceAddress {
	return resourcev2.ResourceAddress{
		Provider: "acme", Authority: "authority-0123456789abcdef", Type: "widgets.example/v1/Widget",
		Scope: benchScope(n), ID: "widget-8f3c2a91-77d0-4b8e-9a1d",
	}
}

//nolint:gochecknoglobals // the scope sizes every benchmark of the key runs
var benchScopeSizes = []int{0, 1, 3, 8}

func BenchmarkAddressKey(b *testing.B) {
	for _, n := range benchScopeSizes {
		address := benchAddress(n)
		b.Run(fmt.Sprintf("scope=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := resourcev2.AddressKey(address); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// BenchmarkAppendAddressKey appends to a buffer the caller keeps, as a loop over many addresses does.
func BenchmarkAppendAddressKey(b *testing.B) {
	for _, n := range benchScopeSizes {
		address := benchAddress(n)
		buffer := make([]byte, 0, 1024)
		b.Run(fmt.Sprintf("scope=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				var err error
				if buffer, err = resourcev2.AppendAddressKey(buffer[:0], address); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkDurableAddressKey(b *testing.B) {
	for _, n := range benchScopeSizes {
		address := resourcev2.DurableAddress{
			Provider: "acme", Type: "widgets.example/v1/Widget",
			Scope: benchScope(n), ID: "widget-8f3c2a91-77d0-4b8e-9a1d",
		}
		b.Run(fmt.Sprintf("scope=%d", n), func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if _, err := address.Key(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
