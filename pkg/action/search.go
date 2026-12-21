package action

import (
	"errors"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/omniviewdev/plugin-sdk/internal/wordlist"
)

// The limits of the words a search reads: a keyword, a label and a description. Characters are runes.
const (
	// MaxKeywords is the most keywords a descriptor or a resource type declares.
	MaxKeywords = 8
	// MaxKeywordRunes is the longest keyword.
	MaxKeywordRunes = 32
	// MaxKeywordBytes is the most bytes a keyword has in UTF-8. A reader that has not yet counted characters bounds
	// a keyword by it.
	MaxKeywordBytes = MaxKeywordRunes * utf8.UTFMax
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
// [MaxKeywords], each one word of 1 to [MaxKeywordRunes] characters with no white space, control or formatting
// character (a bidirectional mark is one), already lowercase, and none twice. Nothing folds or trims a keyword, so what
// an author declared is what a host reads and what a digest pins. A keyword is new, so a host admits it only by these
// rules too.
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
		if strings.IndexFunc(word, notWordRune) >= 0 {
			return errors.New("keyword must be one word without white space, control or formatting characters")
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

// notWordRune reports a character a keyword cannot hold: white space, a control character, and a formatting character
// (category Cf), which holds the bidirectional marks, embeddings, overrides and isolates that make text read in another
// order than it is stored, and the zero-width joiners.
func notWordRune(r rune) bool {
	return unicode.IsSpace(r) || unicode.IsControl(r) || unicode.Is(unicode.Cf, r)
}

// ValidateDescription admits a description of at most [MaxDescriptionRunes] characters whose first sentence is at
// most [MaxFirstSentenceRunes]. It also requires valid UTF-8. It is a rule for an author (see [ValidateAuthored]):
// a host admits the longer description of a plugin built before the limits.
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

// ValidateAuthored admits a descriptor as [Validate] does and holds it to the rules of an author: a label of at most
// [MaxLabelRunes] characters, a description that [ValidateDescription] admits, and, for a connection or plugin action
// with Presentation.Agent set to true, a description that is not blank (an agent reads it as the description of the
// tool and nothing else).
//
// A plugin runs it where it declares or registers an action, so the author sees a breach at build or test time. A host
// never does: what a plugin built on an earlier SDK declared keeps the limits of SDK v0.58.0 under [Validate],
// [ValidateCatalog], [DescriptorDigest] and the decoder. The rules are new, and an installed plugin cannot be fixed by
// a later release of the host.
func ValidateAuthored(d Descriptor) error {
	if _, err := inspectDescriptor(&d); err != nil {
		return err
	}
	return validateAuthoring(&d)
}

// ValidateAuthoredCatalog admits a catalog as [ValidateCatalog] does and holds each descriptor to the rules of
// [ValidateAuthored].
func ValidateAuthoredCatalog(catalog []Descriptor) error {
	if err := ValidateCatalog(catalog); err != nil {
		return err
	}
	for i := range catalog {
		if err := validateAuthoring(&catalog[i]); err != nil {
			return err
		}
	}
	return nil
}

// validateAuthoring holds an admitted descriptor to the limits on its existing members that only an author meets.
func validateAuthoring(d *Descriptor) error {
	if utf8.RuneCountInString(d.Label) > MaxLabelRunes {
		return errors.New("label is longer than 64 characters")
	}
	if err := ValidateDescription(d.Description); err != nil {
		return err
	}
	if (d.Scope == ScopeConnection || d.Scope == ScopePlugin) && d.Presentation != nil &&
		d.Presentation.Agent != nil && *d.Presentation.Agent && strings.TrimSpace(d.Description) == "" {
		return errors.New("agent action requires a description")
	}
	return nil
}

// checkKeywordsJSON bounds the raw list of a descriptor's keywords before the typed decode builds it.
func checkKeywordsJSON(raw []byte) error {
	err := wordlist.CheckJSON(raw, MaxKeywords, MaxKeywordBytes)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, wordlist.ErrItems):
		return errors.New("at most 8 keywords are allowed")
	case errors.Is(err, wordlist.ErrItemBytes):
		return errors.New("keyword must be 1 to 32 characters")
	}
	return errors.New("keywords must be a list of strings")
}
