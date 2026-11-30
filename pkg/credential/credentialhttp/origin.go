package credentialhttp

import (
	"net/http"
	"net/netip"
	"strconv"
	"strings"
)

// Parse the raw authority before net/url gets a chance to unescape anything.
// The resulting spelling is used for comparison, TLS and the HTTP Host field.
func parseOrigin(raw string) (string, bool) {
	scheme, rest, ok := strings.Cut(raw, "://")
	if !ok || !https(scheme) {
		return "", false
	}
	return authority(strings.TrimSuffix(rest, "/"))
}

func https(s string) bool { return len(s) == len("https") && strings.EqualFold(s, "https") }

func authority(raw string) (string, bool) {
	if literal, ok := strings.CutPrefix(raw, "["); ok {
		return ipv6Authority(literal)
	}
	host, port, explicit := strings.Cut(raw, ":")
	// ParseAddr accepts only unambiguous dotted decimal IPv4.
	if addr, err := netip.ParseAddr(host); (err != nil || !addr.Is4()) && !dnsName(host) {
		return "", false
	}
	return withPort(strings.ToLower(host), port, explicit)
}

func ipv6Authority(raw string) (string, bool) {
	literal, tail, ok := strings.Cut(raw, "]")
	addr, err := netip.ParseAddr(literal)
	if !ok || err != nil || !addr.Is6() || addr.Is4In6() || addr.Zone() != "" {
		return "", false
	}
	port, explicit := strings.CutPrefix(tail, ":")
	if tail != "" && !explicit {
		return "", false
	}
	// Expansion or compression is not an origin match.
	return withPort("["+strings.ToLower(literal)+"]", port, explicit)
}

func withPort(host, port string, explicit bool) (string, bool) {
	if !explicit || port == "443" {
		return host, true
	}
	if len(port) == 0 || len(port) > 5 || port[0] < '1' || port[0] > '9' {
		return "", false
	}
	if _, err := strconv.ParseUint(port, 10, 16); err != nil {
		return "", false
	}
	return host + ":" + port, true
}

func dnsName(host string) bool {
	if len(host) == 0 || len(host) > 253 {
		return false
	}
	var last string
	for label := range strings.SplitSeq(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false // Including empty interior labels and trailing dots.
		}
		for i := range len(label) {
			c := label[i]
			if !alphaNumeric(c) && c != '-' {
				return false
			}
		}
		last = label
	}
	return !numericLabel(last)
}

func numericLabel(last string) bool {
	// Refuse legacy decimal, octal, hex and shortened IPv4 spellings that
	// resolvers may interpret as addresses instead of DNS names.
	hex := len(last) >= 2 && last[0] == '0' && (last[1] == 'x' || last[1] == 'X')
	if hex {
		last = last[2:]
	}
	for i := range len(last) {
		c := last[i]
		if c >= '0' && c <= '9' || hex && (c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F') {
			continue
		}
		return false
	}
	return true
}

func alphaNumeric(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func (t *Transport) admit(r *http.Request) error {
	if r == nil || r.URL == nil || r.RequestURI != "" {
		return ErrInvalidRequest
	}
	u := r.URL
	if !https(u.Scheme) || u.User != nil || u.Opaque != "" || u.OmitHost {
		return ErrOrigin
	}
	if !t.matches(u.Host) || r.Host != "" && r.Host != u.Host && !t.matches(r.Host) {
		return ErrOrigin
	}
	// Only origin-form request targets. RawPath can spell the initial slash
	// as %2f. RawQuery is transmitted verbatim, including any literal space.
	if !originPath(u.Path) || u.RawPath != "" && !originPath(u.EscapedPath()) || strings.Contains(u.Path, `\`) {
		return ErrInvalidRequest
	}
	for i := range len(u.RawQuery) {
		if c := u.RawQuery[i]; c <= ' ' || c == 0x7f || c == '#' {
			return ErrInvalidRequest
		}
	}
	if strings.EqualFold(r.Method, http.MethodConnect) || strings.EqualFold(r.Method, http.MethodTrace) ||
		r.Method != "" && !httpToken(r.Method) {
		return ErrInvalidRequest
	}
	return admitFields(r)
}

func (t *Transport) matches(host string) bool {
	if host == t.authority {
		return true
	}
	normal, ok := authority(host)
	return ok && normal == t.authority
}

func httpToken(s string) bool {
	for i := range len(s) {
		if c := s[i]; !alphaNumeric(c) && !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			return false
		}
	}
	return len(s) != 0
}

func admitFields(r *http.Request) error {
	for key, values := range r.Header {
		switch http.CanonicalHeaderKey(key) {
		case "Authorization", "Proxy-Authorization", "Host":
			return ErrHeaderConflict // Even a nil value reserves a header.
		case "Upgrade", "Connection", "Proxy-Connection", "Transfer-Encoding", "Content-Length", "Trailer",
			"Forwarded", "X-Forwarded-Host", "X-Forwarded-Port", "X-Forwarded-Proto",
			"X-Http-Method-Override", "X-Http-Method", "X-Method-Override":
			return ErrInvalidRequest // No competing wire framing, authority or method.
		}
		if !httpToken(key) || !fieldValues(values) {
			return ErrInvalidRequest
		}
	}
	// A request body can populate its trailers after header admission. Do
	// not send an unchecked second set of headers or silently drop updates.
	if len(r.Trailer) != 0 || len(r.TransferEncoding) > 1 ||
		len(r.TransferEncoding) == 1 && r.TransferEncoding[0] != "chunked" ||
		r.ContentLength < -1 || r.Body == nil && r.ContentLength != 0 {
		return ErrInvalidRequest
	}
	return nil
}

func fieldValues(values []string) bool {
	for _, v := range values {
		for i := range len(v) {
			if c := v[i]; c < ' ' && c != '\t' || c == 0x7f {
				return false
			}
		}
	}
	return true
}

func originPath(s string) bool { return s == "" || s[0] == '/' && !strings.HasPrefix(s, "//") }
