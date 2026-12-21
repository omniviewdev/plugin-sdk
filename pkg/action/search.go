package action

import (
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// The limits of the words a search reads: a keyword, a label and a description. Characters are runes.
const (
	// MaxKeywords is the most keywords a descriptor or a resource type declares.
	MaxKeywords = 8
	// MaxKeywordRunes is the longest keyword.
	MaxKeywordRunes = 32
	// MaxLabelRunes is the longest label.
	MaxLabelRunes = 64
	// MaxDescriptionRunes is the longest description.
	MaxDescriptionRunes = 1024
	// MaxFirstSentenceRunes is the longest first sentence of a description (see [FirstSentence]).
	MaxFirstSentenceRunes = 160
)

// FirstSentence returns the text of s up to and including its first '.', '!' or '?' that is followed by white
// space or ends the text. It returns all of s when there is no such stop. The rule is mechanical: it knows no
// abbreviation, so "Use e.g. this one." ends at "e.g.". A search shows this text as a one-line summary, and
// [ValidateDescription] holds it to [MaxFirstSentenceRunes].
func FirstSentence(s string) string {
	for i := range len(s) {
		switch s[i] {
		case '.', '!', '?':
			rest := s[i+1:]
			if rest == "" {
				return s
			}
			if r, _ := utf8.DecodeRuneInString(rest); unicode.IsSpace(r) {
				return s[:i+1]
			}
		}
	}
	return s
}

// ValidateKeywords admits the words a search matches besides the text of a label or a type name: at most
// [MaxKeywords], each one word of 1 to [MaxKeywordRunes] characters with no white space and no control character,
// already lowercase, and none twice. Nothing folds or trims a keyword, so what an author declared is what a host
// reads and what a digest pins.
func ValidateKeywords(words []string) error {
	if len(words) > MaxKeywords {
		return errors.New("at most 8 keywords are allowed")
	}
	for i, word := range words {
		if !utf8.ValidString(word) {
			return errors.New("invalid UTF-8 in keyword")
		}
		if n := utf8.RuneCountInString(word); n < 1 || n > MaxKeywordRunes {
			return errors.New("keyword must be 1 to 32 characters")
		}
		if strings.IndexFunc(word, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return errors.New("keyword must be one word without white space or control characters")
		}
		if word != strings.ToLower(word) {
			return errors.New("keyword must be lowercase")
		}
		if slices.Contains(words[:i], word) {
			return errors.New("duplicate keyword")
		}
	}
	return nil
}

// ValidateDescription admits a description of at most [MaxDescriptionRunes] characters whose first sentence is at
// most [MaxFirstSentenceRunes]. It also requires valid UTF-8.
func ValidateDescription(s string) error {
	if !utf8.ValidString(s) {
		return errors.New("invalid UTF-8 in description")
	}
	if len(s) > MaxDescriptionRunes && utf8.RuneCountInString(s) > MaxDescriptionRunes {
		return errors.New("description is longer than 1,024 characters")
	}
	if len(s) > MaxFirstSentenceRunes && utf8.RuneCountInString(FirstSentence(s)) > MaxFirstSentenceRunes {
		return errors.New("first sentence of the description is longer than 160 characters")
	}
	return nil
}

// validateSearchText admits the words of a descriptor that a search reads. A connection or plugin action that
// opts in to agents has a description: an agent reads it as the description of the tool, and nothing else.
func validateSearchText(d *Descriptor) error {
	if utf8.RuneCountInString(d.Label) > MaxLabelRunes {
		return errors.New("label is longer than 64 characters")
	}
	if err := ValidateDescription(d.Description); err != nil {
		return err
	}
	if err := ValidateKeywords(d.Keywords); err != nil {
		return err
	}
	if (d.Scope == ScopeConnection || d.Scope == ScopePlugin) && d.Presentation != nil &&
		d.Presentation.Agent != nil && *d.Presentation.Agent && strings.TrimSpace(d.Description) == "" {
		return errors.New("agent action requires a description")
	}
	return nil
}
