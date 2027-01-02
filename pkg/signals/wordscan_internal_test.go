package signals

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// Every byte, at every place of a word and on both sides of its end, is found where a text that is read byte by byte
// has it.
func TestALongTextIsReadAsAShortOne(t *testing.T) {
	const length = 3*wordBytes + 1
	for b := range 256 {
		for at := range length {
			text := []byte(strings.Repeat("a", length))
			text[at] = byte(b)
			alone := LogBodyChange([]byte{byte(b)}) == 1
			want := length
			if !alone {
				want = at
			}
			require.Equal(t, want, LogBodyChange(text), "byte %#x at %d", b, at)

			written, repaired := appendString(nil, text)
			require.Equal(t, b >= 0x80, repaired, "byte %#x at %d", b, at)
			var read string
			require.NoError(t, json.Unmarshal(written, &read), "byte %#x at %d", b, at)
			require.Equal(t, strings.ToValidUTF8(string(text), "\ufffd"), read, "byte %#x at %d", b, at)
			short, _ := appendString(nil, []byte{byte(b)})
			require.Equal(t, string(short[1:len(short)-1]), string(written[1+at:len(written)-1-(length-1-at)]),
				"byte %#x at %d", b, at)
		}
	}
}
