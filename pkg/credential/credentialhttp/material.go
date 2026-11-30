package credentialhttp

import (
	"bytes"
	"encoding/base64"

	"github.com/omniviewdev/plugin-sdk/pkg/credential"
)

func authorization(kind string, lease credential.Lease) (string, error) {
	if lease.Type != kind {
		return "", credential.ErrInvalidMaterial
	}
	switch kind {
	case credential.TypeBearer:
		token, err := credential.ReadBearer(lease.Material)
		if err != nil || !bearerToken(token) {
			return "", credential.ErrInvalidMaterial
		}
		return "Bearer " + string(token), nil
	case credential.TypeBasic:
		user, pass, err := credential.ReadBasic(lease.Material)
		if err != nil || bytes.IndexByte(user, ':') >= 0 || hasControl(user) || hasControl(pass) {
			return "", credential.ErrInvalidMaterial
		}
		// Encode directly from mutable bytes. Don't create immutable strings
		// of the username, password or their unencoded concatenation.
		raw := make([]byte, 0, len(user)+1+len(pass))
		raw = append(raw, user...)
		raw = append(raw, ':')
		raw = append(raw, pass...)
		encoded := make([]byte, len("Basic ")+base64.StdEncoding.EncodedLen(len(raw)))
		copy(encoded, "Basic ")
		base64.StdEncoding.Encode(encoded[len("Basic "):], raw)
		clear(raw)
		header := string(encoded)
		clear(encoded)
		return header, nil
	default:
		return "", credential.ErrInvalidMaterial
	}
}

// RFC 6750 b64token, not a JWT parser. In particular, no whitespace or
// control bytes can be interpreted as additional credentials or headers.
func bearerToken(p []byte) bool {
	i := 0
	for i < len(p) {
		c := p[i]
		if !alphaNumeric(c) && c != '-' && c != '.' && c != '_' && c != '~' && c != '+' && c != '/' {
			break
		}
		i++
	}
	if i == 0 {
		return false
	}
	for ; i < len(p); i++ {
		if p[i] != '=' {
			return false
		}
	}
	return true
}

func hasControl(p []byte) bool {
	for _, c := range p {
		if c < 0x20 || c == 0x7f {
			return true
		}
	}
	return false
}
