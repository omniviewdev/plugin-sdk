package link

import (
	"strings"
	"unicode/utf8"
)

// Form is how the values of a kind that a plugin adds are compared. A plugin cannot give a normalizer of its own: the
// host normalizes a value without running the code of a plugin, so it knows only the forms the SDK has.
type Form string

// The forms.
const (
	// FormExact keeps the text as written, with the space around it removed.
	FormExact Form = "exact"
	// FormLower writes the text in lower case, with the space around it removed.
	FormLower Form = "lower"
	// FormHex is the prefix of the spec and then 1 to 64 hex digits, written in lower case.
	FormHex Form = "hex"
	// FormARN is an Amazon Resource Name, as aws.arn takes it.
	FormARN Form = "arn"
	// FormOrigin is the origin of a URL, as http.origin takes it.
	FormOrigin Form = "origin"
	// FormDNS is the name of a host, as dns.name takes it.
	FormDNS Form = "dns"
)

// Bounds of the kinds a plugin adds.
const (
	maxHexFormDigits  = 64
	maxHexFormPrefix  = 16
	maxExactTextBytes = MaxKeyValueBytes
)

// KindSpec declares a kind of key that a plugin adds to the core kinds, in the catalog it sends. It is a pattern: a
// name, the form of its values, its cardinality and its strength. It has no member that says it is sensitive: only
// the host says that a kind is.
type KindSpec struct {
	// Name is "<plugin>.<name>": the name of the plugin that declares it, a dot, and a name of lower-case letters and
	// digits that may be joined by dots, hyphens and underscores. It is not the name of a core kind.
	Name string `json:"name"`
	// Form says how the values of the kind are compared.
	Form Form `json:"form"`
	// Prefix is the text every value of FormHex begins with, such as "vol-", and is empty for every other form. At most
	// 16 bytes of ASCII letters, digits and hyphens.
	Prefix      string      `json:"prefix,omitempty"`
	Cardinality Cardinality `json:"cardinality"`
	Strength    Strength    `json:"strength"`
}

// NewKind makes the kind a plugin's declaration describes. It refuses a name that is not under the name of the plugin,
// that is the name of a core kind or that begins with "@", a form it does not know, a prefix on a form that takes none,
// and a cardinality or a strength that is none. The kind it makes is not sensitive.
func NewKind(plugin string, spec KindSpec) (Kind, error) {
	return newKind(plugin, spec, false)
}

// NewSensitiveKind makes a kind that the host declares sensitive: its values are stored as a keyed hash, matched and
// never returned. A plugin cannot declare one, so the owner is the name the host gives its own kinds.
func NewSensitiveKind(owner string, spec KindSpec) (Kind, error) {
	return newKind(owner, spec, true)
}

func newKind(owner string, spec KindSpec, sensitive bool) (Kind, error) {
	if err := validateKindName(owner, spec.Name); err != nil {
		return Kind{}, err
	}
	if !spec.Cardinality.Valid() || !spec.Strength.Valid() {
		return Kind{}, invalidf(
			"the kind %q needs a cardinality (exclusive or shared) and a strength (strong or weak)",
			spec.Name,
		)
	}
	normalize, loose, err := spec.form()
	if err != nil {
		return Kind{}, err
	}
	return Kind{
		Name: spec.Name, Cardinality: spec.Cardinality, Strength: spec.Strength, Sensitive: sensitive,
		normalize: normalize, loose: loose,
	}, nil
}

// form returns the normalizer of the form of the spec, and whether it accepts any text.
func (s KindSpec) form() (func(string) (string, bool), bool, error) {
	if s.Prefix != "" && s.Form != FormHex {
		return nil, false, invalidf("the kind %q has a prefix, which only the form hex takes", s.Name)
	}
	switch s.Form {
	case FormExact:
		return normalizeExact, true, nil
	case FormLower:
		return func(value string) (string, bool) { return normalizeExact(strings.ToLower(value)) }, true, nil
	case FormHex:
		if len(s.Prefix) > maxHexFormPrefix ||
			s.Prefix != "" && !allBytes(s.Prefix, func(c byte) bool { return isAlnum(c) || c == '-' }) {
			return nil, false, invalidf(
				"the prefix of the kind %q is at most %d letters, digits and hyphens",
				s.Name,
				maxHexFormPrefix,
			)
		}
		prefix := s.Prefix
		return func(value string) (string, bool) { return normalizeHexForm(value, prefix) }, prefix == "", nil
	case FormARN:
		return normalizeARN, false, nil
	case FormOrigin:
		return normalizeOrigin, false, nil
	case FormDNS:
		return normalizeDNS, false, nil
	}
	return nil, false, invalidf("the kind %q has a form that is none of exact, lower, hex, arn, origin or dns", s.Name)
}

// normalizeExact accepts text of printable characters with no space inside, and keeps it as written.
func normalizeExact(value string) (string, bool) {
	text := strings.TrimSpace(value)
	if text == "" || len(text) > maxExactTextBytes || !utf8.ValidString(text) {
		return "", false
	}
	for _, r := range text {
		if r <= ' ' || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return "", false
		}
	}
	return text, true
}

// normalizeHexForm accepts the prefix and 1 to 64 hex digits, and writes it in lower case.
func normalizeHexForm(value, prefix string) (string, bool) {
	text := strings.ToLower(strings.TrimSpace(value))
	digits, ok := strings.CutPrefix(text, strings.ToLower(prefix))
	if !ok || len(digits) > maxHexFormDigits || !allBytes(digits, isLowerHex) {
		return "", false
	}
	return text, true
}

// validateKindName checks the name of a kind that owner declares: "<owner>.<name>" in lower case, of at most
// MaxKindNameBytes, that is not the name of a core kind.
func validateKindName(owner, name string) error {
	if strings.HasPrefix(name, "@") {
		return invalidf("the kind %q begins with @, which the history keeps for the references it stores", name)
	}
	prefix := owner + "."
	rest, ok := strings.CutPrefix(name, prefix)
	if owner == "" || !ok || len(name) > MaxKindNameBytes || !kindWords(rest) {
		return invalidf(
			"the kind %q must be named %s<name> in lower case, of at most %d bytes",
			name,
			prefix,
			MaxKindNameBytes,
		)
	}
	if _, core := Core().Lookup(name); core {
		return invalidf("the kind %q is a core kind, which a plugin does not declare again", name)
	}
	return nil
}

// kindWords reports whether s is words of lower-case letters and digits, joined by single dots, hyphens or underscores,
// that begins with a letter and does not end in a joint.
func kindWords(s string) bool {
	if s == "" || !isLower(s[0]) {
		return false
	}
	joined := false
	for i := range len(s) {
		switch c := s[i]; {
		case isLower(c) || isDigit(c):
			joined = false
		case c == '.' || c == '-' || c == '_':
			if joined {
				return false
			}
			joined = true
		default:
			return false
		}
	}
	return !joined
}
