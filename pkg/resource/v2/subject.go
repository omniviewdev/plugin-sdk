package resourcev2

import "unicode/utf8"

// MaxPartTextBytes is the bound, 256 bytes, on Part.Kind and on Part.Name in a Subject
// that ValidateSubject accepts. Part text is opaque to the SDK, which never splits,
// normalizes or case-folds it, so this bound and being neither empty nor invalid
// UTF-8 are the only rules it holds the text to.
const MaxPartTextBytes = 256

// IsConnectionWide reports whether s names the connection its Route selects and no
// resource. Such a subject has no address and so no AddressKey.
func (s Subject) IsConnectionWide() bool { return s.Reference == nil }

// ValidateSubject checks that s points at something it can name. The route must be
// valid, as AccessRoute decoding requires: a connection that is not empty and is
// valid UTF-8. A reference, when there is one, must be valid, as ResourceReference
// decoding requires: an address that ValidateAddress accepts and an incarnation that
// is not empty and is valid UTF-8. A part needs a reference, so a connection-wide
// subject has none, and its Kind and Name must each be not empty, valid UTF-8 and at
// most MaxPartTextBytes bytes long.
//
// It checks shape and bounds only: it grants nothing, and it gives the text of a part
// no meaning. Its errors are fixed words and never contain the text they refuse. A
// text that is too long is a RESOURCE_LIMIT error and every other refusal is an
// INVALID_REQUEST one.
func ValidateSubject(s Subject) error {
	if err := validateRoute(s.Route); err != nil {
		return err
	}
	if s.Reference != nil {
		if err := validateReference(*s.Reference); err != nil {
			return err
		}
	}
	return validatePart(s.Part, s.Reference != nil)
}

func validatePart(part *Part, hasResource bool) error {
	if part == nil {
		return nil
	}
	if !hasResource {
		return invalid("subject part needs a resource")
	}
	if err := validatePartText("kind", part.Kind); err != nil {
		return err
	}
	return validatePartText("name", part.Name)
}

// validatePartText checks one text of a part. The length is checked first, so that a
// text that is far too long is not scanned.
func validatePartText(member, text string) error {
	if len(text) > MaxPartTextBytes {
		return limited("subject part " + member + " is longer than the byte limit")
	}
	if text == "" || !utf8.ValidString(text) {
		return invalid("subject part " + member + " is empty or not valid UTF-8")
	}
	return nil
}
