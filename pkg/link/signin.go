package link

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"maps"
	"path/filepath"
	"slices"

	"github.com/omniviewdev/plugin-sdk/internal/credentialwire"
)

const (
	// MaxSignIns is the most ways to sign in that one connection holds.
	MaxSignIns = 4
	// MaxSignInParameters is the most parameters of one SignIn: that of the parameters of a credential issuer.
	MaxSignInParameters = credentialwire.MaxParameters
	// maxSignInBytes bounds the value and each parameter of a SignIn: that of the parameter of a credential issuer.
	maxSignInBytes = credentialwire.MaxParameterBytes
	// profileDigestBytes is what a ProfileValue keeps of the digest of its path.
	profileDigestBytes = 8
)

// The names of the parameters of a SignIn that more than one plugin reads.
const (
	ParameterCluster = "cluster"
	ParameterRegion  = "region"
	ParameterRole    = "role"
)

// A SignIn is one way that the configuration of a connection says it signs in: a core kind of key, a value of that
// kind (for [KindAWSProfile], a [ProfileValue]) and the settings that go with it. It holds no secret. It is read from
// the plugin's own configuration, as the keys of a connection are, and a host never writes one.
type SignIn struct {
	Kind       string            `json:"kind"`
	Value      string            `json:"value"`
	Parameters map[string]string `json:"parameters,omitempty"`
}

// SignIns are the ways that one connection signs in. Decoding them from JSON holds the bounds of [MaxSignIns] and
// [MaxSignInParameters] as each entry and parameter is read, so that no more than those are ever made, makes no
// string longer than a value may be, and takes each member once, under exactly its name.
type SignIns []SignIn

// maxSignInLiteral is the longest string literal of the JSON of the sign-ins: a value of the longest length with each
// of its bytes written as a \u escape.
const maxSignInLiteral = 6 * maxSignInBytes

// UnmarshalJSON implements json.Unmarshaler.
func (s *SignIns) UnmarshalJSON(data []byte) error {
	// The literals are measured where they lie, before a decoder copies or makes any of them.
	if longLiteral(data, maxSignInLiteral) {
		return invalidf("a string of the sign-ins is longer than any of their bounds")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	start, err := d.Token()
	if err != nil {
		return invalidf("the sign-ins are not JSON")
	}
	if start == nil {
		*s = nil
		return nil
	}
	if start != json.Delim('[') {
		return invalidf("the sign-ins are not a list")
	}
	entries := SignIns{}
	for d.More() {
		if len(entries) == MaxSignIns {
			return invalidf("a connection holds at most %d sign-ins", MaxSignIns)
		}
		entry, ok := readSignIn(d)
		if !ok {
			return invalidf("sign-in %d of the connection cannot be read", len(entries))
		}
		entries = append(entries, entry)
	}
	*s = entries
	return nil
}

// longLiteral reports whether a string literal of the JSON text holds more than limit bytes between its quotes.
func longLiteral(data []byte, limit int) bool {
	start := -1
	for i := 0; i < len(data); i++ {
		switch {
		case data[i] == '"' && start < 0:
			start = i + 1
		case data[i] == '"':
			if i-start > limit {
				return true
			}
			start = -1
		case data[i] == '\\' && start >= 0:
			i++
		}
	}
	return false
}

// readSignIn reads one entry. Its members are kind, value and parameters, so named and each at most once: a decoder of
// a struct would take a name in any case and keep the last of two.
func readSignIn(d *json.Decoder) (SignIn, bool) {
	entry := SignIn{Kind: "", Value: "", Parameters: nil}
	var parameters boundedParameters
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return entry, false
	}
	members := map[string]any{"kind": &entry.Kind, "value": &entry.Value, "parameters": &parameters}
	for d.More() {
		name, err := d.Token()
		key, isName := name.(string)
		into, known := members[key]
		if err != nil || !isName || !known || d.Decode(into) != nil {
			return entry, false
		}
		delete(members, key)
	}
	_, err := d.Token()
	entry.Parameters = parameters
	return entry, err == nil
}

type boundedParameters map[string]string

// UnmarshalJSON implements json.Unmarshaler.
func (p *boundedParameters) UnmarshalJSON(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	start, err := d.Token()
	if err != nil {
		return invalidf("the parameters are not JSON")
	}
	if start == nil {
		*p = nil
		return nil
	}
	if start != json.Delim('{') {
		return invalidf("the parameters are not an object")
	}
	out := boundedParameters{}
	for d.More() {
		if len(out) == MaxSignInParameters {
			return invalidf("a sign-in has at most %d parameters", MaxSignInParameters)
		}
		name, nameErr := d.Token()
		key, isName := name.(string)
		_, twice := out[key]
		var value string
		if nameErr != nil || !isName || twice || d.Decode(&value) != nil {
			return invalidf("the parameters are not names, each once, with text")
		}
		out[key] = value
	}
	*p = out
	return nil
}

// ValidateSignIns checks the ways a connection signs in: at most [MaxSignIns], each of a core kind, with a value that
// its kind accepts and gives back unchanged, and at most [MaxSignInParameters] parameters, every value one printable
// line of at most 2 KiB. The error wraps [ErrInvalid], names the entry and the member or parameter, and never holds a
// value.
func ValidateSignIns(entries []SignIn) error {
	if len(entries) > MaxSignIns {
		return invalidf("a connection holds at most %d sign-ins", MaxSignIns)
	}
	for i := range entries {
		entry := &entries[i]
		kind, core := Core().Lookup(entry.Kind)
		if !core {
			return invalidf("sign-in %d of the connection: the kind is not a core kind", i)
		}
		if !signInText(entry.Value) {
			return invalidf("sign-in %d of the connection: the value is not one printable line in its bound", i)
		}
		// What a form drops, such as the query of an origin, is not to be held.
		if normal, ok := kind.Normalize(entry.Value); !ok || normal != entry.Value {
			return invalidf("sign-in %d of the connection: the value is not one of the kind %q in its normal form",
				i, kind.Name)
		}
		if len(entry.Parameters) > MaxSignInParameters {
			return invalidf("sign-in %d of the connection: there are more than %d parameters", i, MaxSignInParameters)
		}
		for _, name := range slices.Sorted(maps.Keys(entry.Parameters)) {
			if !credentialwire.ValidFieldName(name) {
				return invalidf("sign-in %d of the connection: a name of its parameters is not one", i)
			}
			if !signInText(entry.Parameters[name]) {
				return invalidf("sign-in %d of the connection: the parameter %q is not one printable line in its bound",
					i, name)
			}
		}
	}
	return nil
}

func signInText(text string) bool {
	return len(text) <= maxSignInBytes && credentialwire.ValidText(text)
}

// ProfileValue is the value of the [KindAWSProfile] key of the profile name in the configuration file at path: the
// name and a digest of the cleaned path, so that two plugins which read one profile of one file give one value. The
// path must be absolute: a home shorthand or a relative path means another file to another process. It reports false
// for such a path, and for a name that the kind does not accept.
func ProfileValue(name, path string) (string, bool) {
	if !filepath.IsAbs(path) {
		return "", false
	}
	digest := sha256.Sum256([]byte(filepath.Clean(path)))
	value := name + "@" + hex.EncodeToString(digest[:profileDigestBytes])
	if normalized, ok := normalizeProfile(value); !ok || normalized != value || !signInText(value) {
		return "", false
	}
	return value, true
}
