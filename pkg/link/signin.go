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
// [MaxSignInParameters] as each entry and parameter is read, so that no more than those are ever made, and refuses a
// member that a [SignIn] does not have.
type SignIns []SignIn

// UnmarshalJSON implements json.Unmarshaler.
func (s *SignIns) UnmarshalJSON(data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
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
		var entry struct {
			Kind       string            `json:"kind"`
			Value      string            `json:"value"`
			Parameters boundedParameters `json:"parameters"`
		}
		if err = d.Decode(&entry); err != nil {
			return invalidf("sign-in %d of the connection cannot be read", len(entries))
		}
		entries = append(entries, SignIn{Kind: entry.Kind, Value: entry.Value, Parameters: entry.Parameters})
	}
	*s = entries
	return nil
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
	for read := 0; d.More(); read++ {
		if read == MaxSignInParameters {
			return invalidf("a sign-in has at most %d parameters", MaxSignInParameters)
		}
		name, nameErr := d.Token()
		key, isName := name.(string)
		var value string
		if nameErr != nil || !isName || d.Decode(&value) != nil {
			return invalidf("the parameters are not names with text")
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
