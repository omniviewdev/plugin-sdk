package ident_test

import (
	"testing"

	"github.com/omniviewdev/plugin-sdk/pkg/ident"
)

func TestClassifyComponent(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want ident.ComponentClass
	}{
		{"empty", "", ident.ComponentInvalid},
		{"dot", ".", ident.ComponentInvalid},
		{"dot dot", "..", ident.ComponentInvalid},
		{"slash", "a/b", ident.ComponentInvalid},
		{"backslash", `a\b`, ident.ComponentInvalid},
		{"colon", "a:b", ident.ComponentInvalid},
		{"space", "a b", ident.ComponentInvalid},
		{"non ASCII", "caf\u00e9", ident.ComponentInvalid},
		{"valid", "acme-widgets_v2.1", ident.ComponentValid},
		{"leading dot", ".acme", ident.ComponentValid},
		{"trailing dot", "acme.", ident.ComponentTrailingDot},
		{"con", "CON", ident.ComponentReserved},
		{"lower case aux", "aux", ident.ComponentReserved},
		{"device with extension", "nul.txt", ident.ComponentReserved},
		{"com1", "COM1", ident.ComponentReserved},
		{"lpt9 with extension", "lpt9.acme", ident.ComponentReserved},
		{"com0", "COM0", ident.ComponentValid},
		{"lpt10", "LPT10", ident.ComponentValid},
		{"con prefix", "console", ident.ComponentValid},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := ident.ClassifyComponent(tc.in); got != tc.want {
				t.Fatalf("ClassifyComponent(%q) = %d, want %d", tc.in, got, tc.want)
			}
		})
	}
}
