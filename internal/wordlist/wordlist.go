// Package wordlist bounds a JSON list of words before anything builds it. A decoder that fills a []string allocates
// for every item of a list the message allows, so a message made of a million empty strings costs a million slots
// before the rule that says "at most 8" can run. CheckJSON reads the list item by item and stops at the first item
// that breaks a limit.
package wordlist

import (
	"bytes"
	"encoding/json"
	"errors"
)

var (
	// ErrItems says the list has more items than allowed.
	ErrItems = errors.New("too many items")
	// ErrItemBytes says an item is longer than allowed.
	ErrItemBytes = errors.New("item too long")
	// ErrShape says the value is not a list of strings.
	ErrShape = errors.New("not a list of strings")
)

// CheckJSON admits a syntactically valid JSON value that is a list of at most maxItems strings of at most
// maxItemBytes bytes each, once decoded. It allocates nothing that grows with the list.
func CheckJSON(raw []byte, maxItems, maxItemBytes int) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	if token, err := decoder.Token(); err != nil || token != json.Delim('[') {
		return ErrShape
	}
	for n := 0; decoder.More(); n++ {
		if n == maxItems {
			return ErrItems
		}
		token, err := decoder.Token()
		if err != nil {
			return ErrShape
		}
		word, ok := token.(string)
		if !ok {
			return ErrShape
		}
		if len(word) > maxItemBytes {
			return ErrItemBytes
		}
	}
	return nil
}
