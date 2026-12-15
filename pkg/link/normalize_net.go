package link

import (
	"encoding/base64"
	"encoding/hex"
	"net/netip"
	"strconv"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/idna"
)

// Shapes of names, addresses and digests.
const (
	maxDNSBytes     = 253
	minDNSLabels    = 2
	maxPort         = 65535
	httpPort        = 80
	httpsPort       = 443
	spkiBytes       = 32
	spkiHexDigits   = 2 * spkiBytes
	uuidHexDigits   = 32
	uuidTextBytes   = 36
	uuidGroup1      = 8
	uuidGroup2      = 12
	uuidGroup3      = 16
	uuidGroup4      = 20
	uuidHyphen1     = 8
	uuidHyphen2     = 13
	uuidHyphen3     = 18
	uuidHyphen4     = 23
	maxProfileBytes = 256
	minProfileHash  = 8
	maxProfileHash  = 64
	maxSchemeBytes  = 32
	asciiLimit      = 0x80
)

func isAlpha(c byte) bool { return isLower(c) || isUpper(c) }

// normalizeDNS accepts a name of a host in lower case, with no trailing dot, of at least two labels: a name of one
// label names a thing of one network, not a value two plugins can share. A name in Unicode is written as the labels
// of IDNA, and a name that ends in a number, an address, is none. A label of "*" is accepted as the first, for a
// name of a record.
func normalizeDNS(value string) (string, bool) {
	name, ok := toASCIIHost(strings.TrimSuffix(strings.TrimSpace(value), "."))
	if !ok || name == "" || len(name) > maxDNSBytes {
		return "", false
	}
	labels := strings.Count(name, ".") + 1
	if labels < minDNSLabels {
		return "", false
	}
	rest := name
	for i := range labels {
		label, tail, _ := strings.Cut(rest, ".")
		if !validHostLabel(label, i == 0) {
			return "", false
		}
		rest = tail
	}
	if allBytes(name[strings.LastIndexByte(name, '.')+1:], isDigit) {
		return "", false
	}
	return name, true
}

// toASCIIHost writes a host name in lower case, and as the labels of IDNA when it is not ASCII.
func toASCIIHost(name string) (string, bool) {
	for i := range len(name) {
		if name[i] >= asciiLimit {
			ascii, err := idna.Lookup.ToASCII(name)
			return ascii, err == nil
		}
	}
	return strings.ToLower(name), true
}

// validHostLabel reports whether s is a label of a name in lower case: letters, digits, hyphens and underscores,
// with no hyphen at either end. A label of "*" is valid when it is the first.
func validHostLabel(s string, first bool) bool {
	if s == "*" {
		return first
	}
	if s == "" || len(s) > maxDNSLabelBytes || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	return allBytes(s, func(c byte) bool { return isLower(c) || isDigit(c) || c == '-' || c == '_' })
}

// normalizeIP accepts the address of an interface, written as its text is canonical: an IPv4 address in a mapped
// form is written as IPv4, and a zone is dropped. An address that names no interface, that of "unspecified", of the
// loopback or of multicast, is none: it would join things that have nothing to do with one another.
func normalizeIP(value string) (string, bool) {
	addr, err := netip.ParseAddr(strings.TrimSpace(value))
	if err != nil {
		return "", false
	}
	addr = addr.Unmap().WithZone("")
	if addr.IsUnspecified() || addr.IsLoopback() || addr.IsMulticast() {
		return "", false
	}
	return addr.String(), true
}

// normalizeOrigin accepts the origin of a URL, "scheme://host[:port]", with the scheme and the host in lower case and
// the port dropped when it is that of the scheme. The path, the query and the fragment are not part of an origin and
// are dropped. A URL with a user is none: what it carries is a credential.
func normalizeOrigin(value string) (string, bool) {
	scheme, rest, ok := strings.Cut(strings.TrimSpace(value), "://")
	if !ok || !validScheme(scheme) {
		return "", false
	}
	authority := rest
	if end := strings.IndexAny(rest, "/?#"); end >= 0 {
		authority = rest[:end]
	}
	if strings.Contains(authority, "@") {
		return "", false
	}
	host, port, ok := splitHostPort(authority)
	if !ok {
		return "", false
	}
	host, ok = normalizeOriginHost(host)
	if !ok {
		return "", false
	}
	scheme = strings.ToLower(scheme)
	if port == "" || port == strconv.Itoa(defaultPort(scheme)) {
		return scheme + "://" + host, true
	}
	return scheme + "://" + host + ":" + port, true
}

func validScheme(s string) bool {
	return s != "" && len(s) <= maxSchemeBytes && isAlpha(s[0]) &&
		allBytes(s, func(c byte) bool { return isAlnum(c) || c == '+' || c == '-' || c == '.' })
}

func defaultPort(scheme string) int {
	switch scheme {
	case "http", "ws":
		return httpPort
	case "https", "wss":
		return httpsPort
	}
	return 0
}

// splitHostPort splits the authority of a URL into a host, which an address of IPv6 keeps the brackets of, and a
// port in its canonical text, which is empty when there is none.
func splitHostPort(authority string) (string, string, bool) {
	hostEnd := len(authority)
	if strings.HasPrefix(authority, "[") {
		end := strings.IndexByte(authority, ']')
		if end < 0 {
			return "", "", false
		}
		hostEnd = end + 1
	} else if colon := strings.LastIndexByte(authority, ':'); colon >= 0 {
		hostEnd = colon
	}
	host, tail := authority[:hostEnd], authority[hostEnd:]
	if tail == "" {
		return host, "", true
	}
	digits, found := strings.CutPrefix(tail, ":")
	if !found || !allBytes(digits, isDigit) {
		return "", "", false
	}
	number, err := strconv.Atoi(digits)
	if err != nil || number < 1 || number > maxPort {
		return "", "", false
	}
	return host, strconv.Itoa(number), true
}

// normalizeOriginHost writes the host of an origin: an address as it is canonical, a name in lower case.
func normalizeOriginHost(host string) (string, bool) {
	if inner, bracketed := strings.CutPrefix(host, "["); bracketed {
		addr, err := netip.ParseAddr(strings.TrimSuffix(inner, "]"))
		if err != nil || !addr.Is6() {
			return "", false
		}
		return "[" + addr.WithZone("").String() + "]", true
	}
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Unmap().String(), true
	}
	name, ok := toASCIIHost(host)
	if !ok || name == "" || len(name) > maxDNSBytes {
		return "", false
	}
	rest := name
	for range strings.Count(name, ".") + 1 {
		label, tail, _ := strings.Cut(rest, ".")
		if !validHostLabel(label, false) {
			return "", false
		}
		rest = tail
	}
	return name, true
}

// normalizeSPKI accepts the SHA-256 of the public key of a certificate, as 64 hex digits (with or without colons
// between the bytes) or as base64, and writes it as 64 lower-case hex digits.
func normalizeSPKI(value string) (string, bool) {
	text := strings.TrimSpace(value)
	if strings.Contains(text, ":") {
		text = strings.ReplaceAll(text, ":", "")
	}
	if len(text) == spkiHexDigits {
		raw, err := hex.DecodeString(text)
		if err != nil {
			return "", false
		}
		return hex.EncodeToString(raw), true
	}
	encodings := [...]*base64.Encoding{
		base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding,
	}
	for _, encoding := range encodings {
		if raw, err := encoding.DecodeString(text); err == nil && len(raw) == spkiBytes {
			return hex.EncodeToString(raw), true
		}
	}
	return "", false
}

// normalizeUUID accepts a UUID with its hyphens or without, and writes it in lower case with them.
func normalizeUUID(value string) (string, bool) {
	text := strings.ToLower(strings.TrimSpace(value))
	compact := text
	if len(text) == uuidTextBytes {
		if text[uuidHyphen1] != '-' || text[uuidHyphen2] != '-' || text[uuidHyphen3] != '-' ||
			text[uuidHyphen4] != '-' {
			return "", false
		}
		compact = strings.ReplaceAll(text, "-", "")
	}
	if len(compact) != uuidHexDigits || !allBytes(compact, isLowerHex) {
		return "", false
	}
	if len(text) == uuidTextBytes {
		return text, true
	}
	return compact[:uuidGroup1] + "-" + compact[uuidGroup1:uuidGroup2] + "-" + compact[uuidGroup2:uuidGroup3] + "-" +
		compact[uuidGroup3:uuidGroup4] + "-" + compact[uuidGroup4:], true
}

// normalizeProfile accepts the name of a profile of credentials and a digest of the file it comes from, "name@digest":
// a name alone is the name of a profile of any machine. The digest is 8 to 64 hex digits and is written in lower case.
func normalizeProfile(value string) (string, bool) {
	text := strings.TrimSpace(value)
	at := strings.LastIndexByte(text, '@')
	if at <= 0 || len(text) > maxProfileBytes {
		return "", false
	}
	name, digest := text[:at], strings.ToLower(text[at+1:])
	if len(digest) < minProfileHash || len(digest) > maxProfileHash || !allBytes(digest, isLowerHex) ||
		!utf8.ValidString(name) {
		return "", false
	}
	for i := range len(name) {
		if name[i] <= ' ' || name[i] == 0x7f {
			return "", false
		}
	}
	return name + "@" + digest, true
}
