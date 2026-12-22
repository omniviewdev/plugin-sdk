package eval

import (
	"errors"
	"testing"

	"cel.dev/cel-go/common/types"
)

// Bytes that cannot fit are refused by their length, before their base64 text is built.
func TestBytesOverTheCapAreNotEncoded(t *testing.T) {
	value := types.Bytes(make([]byte, 1<<20))
	got, err := encodeJSON(nil, value, MaxEvidenceBytes)
	if !errors.Is(err, errTooLarge) || len(got) != 0 {
		t.Fatalf("%d bytes written, %v", len(got), err)
	}
}
