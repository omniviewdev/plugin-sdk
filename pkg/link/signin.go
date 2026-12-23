package link

import (
	"crypto/sha256"
	"encoding/hex"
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
	// maxParameterName bounds the name of a parameter of a SignIn.
	maxParameterName = 64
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

// ValidateSignIns checks the ways a connection signs in: at most [MaxSignIns], each of a core kind, with a value that
// its kind accepts and at most [MaxSignInParameters] parameters, every value one printable line of at most 2 KiB. The
// error wraps [ErrInvalid], names the entry and the member or parameter, and never holds a value.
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
		if _, ok := kind.Normalize(entry.Value); !ok {
			return invalidf("sign-in %d of the connection: the value is not one that the kind %q accepts", i, kind.Name)
		}
		if len(entry.Parameters) > MaxSignInParameters {
			return invalidf("sign-in %d of the connection: there are more than %d parameters", i, MaxSignInParameters)
		}
		for _, name := range slices.Sorted(maps.Keys(entry.Parameters)) {
			if !parameterName(name) {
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

func parameterName(name string) bool {
	if name == "" || len(name) > maxParameterName {
		return false
	}
	for i := range len(name) {
		switch c := name[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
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
	if normalized, ok := normalizeProfile(value); !ok || normalized != value {
		return "", false
	}
	return value, true
}
