package eval

import (
	"errors"
	"testing"

	"cel.dev/cel-go/common/types"
)

// Bytes that cannot fit are refused by their length, before their base64 text is built.
func TestBytesOverTheCapAreNotEncoded(t *testing.T) {
	value := types.Bytes(make([]byte, 1<<20))
	buffer := make([]byte, 0, 2*MaxEvidenceBytes)
	allocations := testing.AllocsPerRun(10, func() {
		if _, err := encodeJSON(buffer, value, MaxEvidenceBytes); !errors.Is(err, errTooLarge) {
			t.Fatal(err)
		}
	})
	// The one allocation is the value itself, which the call boxes.
	if allocations > 1 {
		t.Fatalf("%v allocations", allocations)
	}
}
