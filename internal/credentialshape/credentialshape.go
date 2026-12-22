// Package credentialshape recognizes what looks like a credential: a name that says that its value is one, and a value
// that has the form of one. It is the one set of these rules, which the resource history policy keeps out of history
// and the signals settings refuse to carry. It is a safety net for the accident of a credential in the wrong place and
// not a promise: no heuristic finds every one.
package credentialshape

import "strings"

// words are the words that make a name name a credential, in lower case.
//
//nolint:gochecknoglobals // An immutable list, not built again for every name.
var words = [...]string{
	"password", "passwd", "passphrase", "secret", "token", "credential",
	"apikey", "api-key", "api_key", "private-key", "private_key", "privatekey",
	"access-key", "access_key", "accesskey", "bearer", "basicauth",
	"connection-string", "connection_string", "connectionstring",
}

// NamesCredential reports whether a name, such as the key of a label or the name of a setting, holds a word that says
// that its value is a credential. ASCII letters match in either case.
func NamesCredential(name string) bool {
	for _, word := range words {
		if ContainsFold(name, word) {
			return true
		}
	}
	return false
}

// prefixes are the beginnings of well-known credential formats. Each counts only with at least minTail characters after
// it, so a name that merely starts alike is not mistaken for one.
//
//nolint:gochecknoglobals // An immutable list, not built again for every value.
var prefixes = [...]string{
	"ghp_", "gho_", "ghu_", "ghs_", "ghr_", "github_pat_", // GitHub
	"glpat-",                                             // GitLab
	"xoxb-", "xoxp-", "xoxa-", "xoxr-", "xoxs-", "xapp-", // Slack
	"sk_live_", "sk_test_", "rk_live_", "rk_test_", // Stripe
	"ya29.",     // Google OAuth access token
	"npm_",      // npm
	"dckr_pat_", // Docker Hub
	"hvs.",      // Vault
	"SG.",       // SendGrid
}

const (
	minTail       = 16
	minBearerTail = 8
)

// Value reports whether a value has the form of a credential: a well-known token prefix, an AWS access key ID, a
// Google API key, a JSON Web Token, PEM armor, a "bearer " credential, a URL with credentials before its host, or a
// word of NamesCredential that the value assigns to.
func Value(value string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(value, prefix) && len(value)-len(prefix) >= minTail {
			return true
		}
	}
	switch {
	case awsAccessKeyID(value), googleAPIKey(value):
		return true
	case strings.HasPrefix(value, "eyJ") && strings.Count(value, ".") >= 2: // a JSON Web Token
		return true
	case strings.Contains(value, "-----BEGIN "): // PEM armor
		return true
	case HasPrefixFold(value, "bearer ") && len(value) >= len("bearer ")+minBearerTail:
		return true
	}
	return urlWithUserinfo(value) || assigns(value)
}

// awsAccessKeyID reports whether v is an AWS access key ID: AKIA or ASIA and 16 upper-case letters or digits.
func awsAccessKeyID(v string) bool {
	if len(v) != 20 || (!strings.HasPrefix(v, "AKIA") && !strings.HasPrefix(v, "ASIA")) {
		return false
	}
	for i := 4; i < len(v); i++ {
		if !upperOrDigit(v[i]) {
			return false
		}
	}
	return true
}

func upperOrDigit(c byte) bool { return c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' }

// googleAPIKey reports whether v is a Google API key: AIza and 35 letters, digits, "-" or "_".
func googleAPIKey(v string) bool {
	if len(v) != 39 || !strings.HasPrefix(v, "AIza") {
		return false
	}
	for i := 4; i < len(v); i++ {
		if !urlSafeAlphanumeric(v[i]) {
			return false
		}
	}
	return true
}

func urlSafeAlphanumeric(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_'
}

// urlWithUserinfo reports whether v holds a URL with credentials before its host.
func urlWithUserinfo(v string) bool {
	_, rest, found := strings.Cut(v, "://")
	if !found {
		return false
	}
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		rest = rest[:end]
	}
	return strings.Contains(rest, "@")
}

// assigns reports whether v assigns a credential word inside itself, as a connection string or a query does:
// "password=...", "token: ...". A value with neither "=" nor ":", which is every ordinary Kubernetes label value, is
// not searched.
func assigns(v string) bool {
	if !strings.ContainsAny(v, "=:") {
		return false
	}
	for _, word := range words {
		for i := 0; i+len(word) < len(v); i++ {
			if next := v[i+len(word)]; (next == '=' || next == ':') && EqualFold(v[i:i+len(word)], word) {
				return true
			}
		}
	}
	return false
}

func lowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// EqualFold compares ASCII letters without regard to case and every other byte exactly.
func EqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range len(a) {
		if lowerASCII(a[i]) != lowerASCII(b[i]) {
			return false
		}
	}
	return true
}

// HasPrefixFold reports whether s begins with prefix, as EqualFold compares.
func HasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && EqualFold(s[:len(prefix)], prefix)
}

// ContainsFold reports whether s holds sub, as EqualFold compares.
func ContainsFold(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if EqualFold(s[i:i+len(sub)], sub) {
			return true
		}
	}
	return false
}
