package types

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/internal/jsonbound"
	"github.com/omniviewdev/plugin-sdk/pkg/ident"
)

// MaxFormerIDs is the most ids that one connection says it had before.
const MaxFormerIDs = 4

// FormerIDs are the ids that one connection had before. Decoding them from JSON holds [MaxFormerIDs] as each is read,
// makes no string longer than an id may be written, and keeps only ids that are text, not empty and at most
// ident.MaxConnectionIDBytes.
type FormerIDs []string

// maxFormerIDLiteral is the longest string literal of the JSON of an id: an id of the longest length with each of its
// bytes written as a \u escape.
const maxFormerIDLiteral = 6 * ident.MaxConnectionIDBytes

// errFormerIDs holds nothing of the text that was refused.
var errFormerIDs = errors.New("the former ids of the connection are not a list of ids in its bounds")

// UnmarshalJSON implements json.Unmarshaler.
func (f *FormerIDs) UnmarshalJSON(data []byte) error {
	// A decoder would replace a byte that is not text, so it is asked here.
	if jsonbound.LongLiteral(data, maxFormerIDLiteral) || !utf8.Valid(data) {
		return errFormerIDs
	}
	d := json.NewDecoder(bytes.NewReader(data))
	start, err := d.Token()
	if err != nil {
		return errFormerIDs
	}
	if start == nil {
		*f = nil
		return nil
	}
	if start != json.Delim('[') {
		return errFormerIDs
	}
	ids := FormerIDs{}
	for d.More() {
		var id string
		if len(ids) == MaxFormerIDs {
			return fmt.Errorf("%w: at most %d", errFormerIDs, MaxFormerIDs)
		}
		// The literal bound is that of an id with every byte escaped: the id itself is measured before it is kept.
		if err = d.Decode(&id); err != nil || id == "" || len(id) > ident.MaxConnectionIDBytes {
			return errFormerIDs
		}
		ids = append(ids, id)
	}
	*f = ids
	return nil
}
