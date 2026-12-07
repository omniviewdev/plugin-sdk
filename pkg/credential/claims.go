package credential

import (
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/net/idna"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
	pb "github.com/omniviewdev/plugin-sdk/proto/v1/credential"
)

// ClaimOrigin is the kind of a claim which names a network origin: a scheme, a host and a port. It is
// the one kind the target a consumer reports ([WithTarget]) and the audience an issuer names
// ([IssuedLease].Target) may carry; a peer which negotiated either refuses another kind. Build the
// value with [Origin], which writes it in the only form the peers accept.
const ClaimOrigin = "origin"

// Origin returns the claim for the network origin scheme://host[:port], in canonical form, so that the
// peers and the host compare claims byte for byte:
//
//   - the scheme and the host are lowercase, and an international host name is converted to its ASCII
//     form (an IDNA lookup);
//   - an IPv6 literal is in brackets, in its shortest form, without a zone; an IPv4 literal is dotted
//     decimal; any other host is a DNS name with no trailing dot and no all-numeric last label, which a
//     resolver could read as an address;
//   - the port is always written: the scheme's default (80 for http, 443 for https, 22 for ssh) when none
//     is given, and an explicit one for any other scheme;
//   - user information, a path, a query and a fragment are refused, not dropped.
//
// Anything else is [ErrInvalidTarget]. A claim is public: hosts display and compare it. Never put a
// secret in one; leaving out user information, path and query keeps one out of an origin.
func Origin(origin string) (Claim, error) {
	value, ok := canonicalOrigin(origin)
	if !ok {
		return Claim{}, ErrInvalidTarget
	}
	return Claim{Kind: ClaimOrigin, Value: value}, nil
}

// admitsTarget reports whether claims are a target the peers admit, whether a consumer's report or an
// issuer's audience: at most 32, none repeated, each of the one kind the vocabulary has and with a value
// in canonical form. A peer which negotiated the feature refuses anything else.
func admitsTarget(claims []Claim) bool {
	if len(claims) > cw.MaxClaims {
		return false
	}
	for i, c := range claims {
		canonical, ok := canonicalOrigin(c.Value)
		if c.Kind != ClaimOrigin || !ok || canonical != c.Value || slices.Contains(claims[:i], c) {
			return false
		}
	}
	return true
}

func admitsWireTarget(claims []*pb.Claim) bool { return admitsTarget(convertList(claims, fromClaim)) }

// canonicalOrigin returns the canonical spelling of an origin, which is its own canonical spelling.
func canonicalOrigin(raw string) (string, bool) {
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok || len(raw) > cw.MaxClaimBytes {
		return "", false
	}
	scheme = strings.Map(lowerASCII, scheme) // Not ToLower: the Kelvin sign would become a k.
	if !validScheme(scheme) {
		return "", false
	}
	host, port, explicit, ok := splitAuthority(rest)
	if !ok {
		return "", false
	}
	if !explicit {
		if port, ok = defaultPort(scheme); !ok {
			return "", false
		}
	} else if port, ok = canonicalPort(port); !ok {
		return "", false
	}
	return scheme + "://" + host + ":" + port, true
}

func lowerASCII(r rune) rune {
	if r >= 'A' && r <= 'Z' {
		return r + 'a' - 'A'
	}
	return r
}

func validScheme(s string) bool {
	if s == "" || len(s) > 16 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z':
		case i > 0 && (c >= '0' && c <= '9' || c == '+' || c == '-' || c == '.'):
		default:
			return false
		}
	}
	return true
}

func defaultPort(scheme string) (string, bool) {
	switch scheme {
	case "http":
		return "80", true
	case "https":
		return "443", true
	case "ssh":
		return "22", true
	}
	return "", false
}

// splitAuthority splits what follows the scheme into a canonical host and an unparsed port. Anything
// after the host which is not a port (user information, path, query, fragment) fails to parse.
func splitAuthority(rest string) (host, port string, explicit, ok bool) {
	if inner, bracketed := strings.CutPrefix(rest, "["); bracketed {
		literal, tail, closed := strings.Cut(inner, "]")
		addr, err := netip.ParseAddr(literal)
		if !closed || err != nil || !addr.Is6() || addr.Is4In6() || addr.Zone() != "" {
			return "", "", false, false
		}
		host = "[" + addr.String() + "]"
		if tail == "" {
			return host, "", false, true
		}
		port, explicit = strings.CutPrefix(tail, ":")
		return host, port, explicit, explicit
	}
	name, port, explicit := strings.Cut(rest, ":") // A second colon lands in the port, which refuses it.
	host, ok = canonicalHost(name)
	return host, port, explicit, ok
}

func canonicalHost(name string) (string, bool) {
	if addr, err := netip.ParseAddr(name); err == nil {
		return addr.String(), true // The name has no colon, so the only address it can be is dotted-decimal IPv4.
	}
	ascii, err := idna.Lookup.ToASCII(name)
	if err != nil || !dnsName(ascii) {
		return "", false
	}
	return ascii, true
}

// dnsName admits lowercase LDH labels, at most 63 bytes each and 253 in all. The last label must start
// with a letter: legacy decimal, octal, hex and shortened IPv4 spellings end in a number.
func dnsName(name string) bool {
	if len(name) > 253 {
		return false
	}
	var last string
	for label := range strings.SplitSeq(name, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false // Including an empty interior label and a trailing dot.
		}
		for i := range len(label) {
			c := label[i]
			lower, digit := c >= 'a' && c <= 'z', c >= '0' && c <= '9'
			if !lower && !digit && c != '-' {
				return false
			}
		}
		last = label
	}
	return last[0] >= 'a'
}

func canonicalPort(port string) (string, bool) {
	if len(port) > 5 {
		return "", false
	}
	n := 0
	for i := range len(port) {
		if port[i] < '0' || port[i] > '9' {
			return "", false
		}
		n = n*10 + int(port[i]-'0')
	}
	if n < 1 || n > 65535 {
		return "", false
	}
	return strconv.Itoa(n), true
}
