package credential //nolint:testpackage // Exercises the unexported canonical form the peers compare.

import (
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	cw "github.com/omniviewdev/plugin-sdk/internal/credentialwire"
)

func originClaim(t testing.TB, raw string) Claim {
	t.Helper()
	claim, err := Origin(raw)
	require.NoError(t, err)
	return claim
}

// nameOf is a host name of exactly n bytes: labels of 63 letters and one shorter, joined by dots.
func nameOf(n int) string {
	var labels []string
	for n > 63 {
		labels = append(labels, strings.Repeat("a", 63))
		n -= 64 // The label and its dot.
	}
	return strings.Join(append(labels, strings.Repeat("a", n)), ".")
}

func TestOriginWritesTheCanonicalForm(t *testing.T) {
	for _, tc := range []struct{ name, raw, want string }{
		{"default port of https made explicit", "https://registry.example.test", "https://registry.example.test:443"},
		{"default port of http", "http://registry.example.test", "http://registry.example.test:80"},
		{"default port of ssh", "ssh://git.example.test", "ssh://git.example.test:22"},
		{"scheme and host lowercased", "HTTPS://Registry.Example.TEST", "https://registry.example.test:443"},
		{"explicit port kept", "https://registry.example.test:8443", "https://registry.example.test:8443"},
		{"port equal to the default kept", "https://registry.example.test:443", "https://registry.example.test:443"},
		{"leading zeros of a port dropped", "https://registry.example.test:00443", "https://registry.example.test:443"},
		{"scheme without a default needs and keeps its port", "grpc://registry.example.test:50051",
			"grpc://registry.example.test:50051"},
		{"scheme characters", "git+ssh.v2://registry.example.test:22", "git+ssh.v2://registry.example.test:22"},
		{"international name converted to ASCII", "https://bücher.example.test", "https://xn--bcher-kva.example.test:443"},
		{"international name in capitals", "https://BÜCHER.example.test:8443", "https://xn--bcher-kva.example.test:8443"},
		{"name already in ASCII form", "https://xn--bcher-kva.example.test", "https://xn--bcher-kva.example.test:443"},
		{"characters which IDNA ignores are dropped", "https://registry\u200b.example.test",
			"https://registry.example.test:443"},
		{"raw input of exactly the claim limit", "https://" + strings.Repeat("\u200b", 161) + "registry.example.test",
			"https://registry.example.test:443"},
		{"single label", "https://registry:5000", "https://registry:5000"},
		{"scheme of 16 bytes", "abcdefghijklmnop://registry.example.test:1", "abcdefghijklmnop://registry.example.test:1"},
		{"label of 63 bytes", "https://" + nameOf(63) + ".test", "https://" + nameOf(63) + ".test:443"},
		{"name of 253 bytes", "https://" + nameOf(253), "https://" + nameOf(253) + ":443"},
		{"IPv4 literal", "https://192.0.2.10", "https://192.0.2.10:443"},
		{"IPv6 literal in its shortest form", "https://[2001:DB8:0:0:0:0:0:1]", "https://[2001:db8::1]:443"},
		{"IPv6 literal with a port", "https://[::1]:8443", "https://[::1]:8443"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claim, err := Origin(tc.raw)
			require.NoError(t, err)
			require.Equal(t, Claim{Kind: ClaimOrigin, Value: tc.want}, claim)
			require.True(t, admitsTarget([]Claim{claim}), "a claim Origin builds is one the peers admit")
			again, err := Origin(claim.Value)
			require.NoError(t, err)
			require.Equal(t, claim, again, "the canonical form is its own canonical form")
		})
	}
}

func TestOriginRefusesWhatIsNotAnOrigin(t *testing.T) {
	longLabel := strings.Repeat("a", 64)
	var longName []string
	for range 5 {
		longName = append(longName, strings.Repeat("a", 60))
	}
	for _, tc := range []struct{ name, raw string }{
		{"nothing", ""},
		{"no scheme", "registry.example.test"},
		{"empty scheme", "://registry.example.test"},
		{"scheme starting with a digit", "1http://registry.example.test:443"},
		{"scheme with a space", "ht tp://registry.example.test:443"},
		{"scheme with a leading dash", "-http://registry.example.test:443"},
		{"scheme with a leading plus", "+http://registry.example.test:443"},
		{"scheme with an underscore", "ht_tp://registry.example.test:443"},
		{"scheme in non-ASCII letters", "h\u0442tp://registry.example.test:443"},
		{"Kelvin sign in a scheme", "\u212Aws://registry.example.test:443"},
		{"scheme too long", strings.Repeat("a", 17) + "://registry.example.test:1"},
		{"name of 254 bytes", "https://" + nameOf(254) + ":443"},
		{"no host", "https://"},
		{"no host with a port", "https://:443"},
		{"scheme without a default and no port", "grpc://registry.example.test"},
		{"empty port", "https://registry.example.test:"},
		{"port zero", "https://registry.example.test:0"},
		{"port too large", "https://registry.example.test:65536"},
		{"port too long", "https://registry.example.test:000443"},
		{"port not a number", "https://registry.example.test:44a"},
		{"port with a sign", "https://registry.example.test:+443"},
		{"two ports", "https://registry.example.test:443:443"},
		{"user name", "https://user@registry.example.test"},
		{"user name and password", "https://user:secret@registry.example.test"},
		{"root path", "https://registry.example.test/"},
		{"path", "https://registry.example.test/v2/"},
		{"query", "https://registry.example.test?token=secret"},
		{"fragment", "https://registry.example.test#fragment"},
		{"backslash", "https://registry.example.test\\path"},
		{"second scheme separator", "https://registry.example.test://x"},
		{"trailing dot", "https://registry.example.test."},
		{"leading dot", "https://.registry.example.test"},
		{"empty label", "https://registry..example.test"},
		{"label starting with a hyphen", "https://-registry.example.test"},
		{"label ending with a hyphen", "https://registry-.example.test"},
		{"underscore", "https://registry_one.example.test"},
		{"space", "https://registry example.test"},
		{"trailing newline", "https://registry.example.test\n"},
		{"label of 64 bytes", "https://" + longLabel + ".test"},
		{"name of more than 253 bytes", "https://" + strings.Join(longName, ".") + ".test"},
		{"shortened IPv4", "https://127.1"},
		{"hex IPv4", "https://0x7f.0.0.1"},
		{"decimal IPv4", "https://2130706433"},
		{"IPv4 with a leading zero", "https://01.2.3.4"},
		{"five numeric labels", "https://1.2.3.4.5"},
		{"unclosed IPv6 literal", "https://[::1"},
		{"text after an IPv6 literal", "https://[::1]x"},
		{"IPv6 literal with a zone", "https://[fe80::1%eth0]"},
		{"IPv4-mapped IPv6 literal", "https://[::ffff:192.0.2.1]"},
		{"IPv6 literal without brackets", "https://::1"},
		{"IPv4 literal in brackets", "https://[192.0.2.1]"},
		{"empty brackets", "https://[]"},
		{"label which is not valid punycode", "https://xn--.example.test"},
		{"more than the claim limit", "https://" + strings.Repeat("a.", cw.MaxClaimBytes) + "test"},
		{"raw input one byte over the claim limit", "https://" + strings.Repeat("\u200b", 161) + "aregistry.example.test"},
		{"raw input padded far over the limit with characters IDNA ignores",
			"https://" + strings.Repeat("\u200b", cw.MaxClaimBytes) + "registry.example.test"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claim, err := Origin(tc.raw)
			require.ErrorIs(t, err, ErrInvalidTarget)
			require.Equal(t, Claim{}, claim)
		})
	}
}

// The peers never normalise: they refuse every spelling but the one Origin writes, so a host compares
// claims byte for byte.
func TestTargetClaimsAreAdmittedOnlyInCanonicalForm(t *testing.T) {
	canonical := originClaim(t, "https://registry.example.test")
	many := make([]Claim, cw.MaxClaims+1)
	for i := range many {
		many[i] = originClaim(t, "https://host"+strconv.Itoa(i)+".example.test")
	}
	require.True(t, admitsTarget(nil))
	require.True(t, admitsTarget([]Claim{canonical}))
	require.True(t, admitsTarget(many[:cw.MaxClaims]), "the limit itself is allowed")
	for name, claims := range map[string][]Claim{
		"too many":                    many,
		"repeated":                    {canonical, canonical},
		"empty claim":                 {{}},
		"another kind":                {{Kind: "host", Value: "registry.example.test"}},
		"another kind with an origin": {{Kind: "url", Value: canonical.Value}},
		"kind in capitals":            {{Kind: "Origin", Value: canonical.Value}},
		"kind with a space":           {{Kind: "origin ", Value: canonical.Value}},
		"host in capitals":            {{Kind: ClaimOrigin, Value: "https://Registry.example.test:443"}},
		"scheme in capitals":          {{Kind: ClaimOrigin, Value: "HTTPS://registry.example.test:443"}},
		"default port left out":       {{Kind: ClaimOrigin, Value: "https://registry.example.test"}},
		"port with leading zeros":     {{Kind: ClaimOrigin, Value: "https://registry.example.test:0443"}},
		"international name":          {{Kind: ClaimOrigin, Value: "https://bücher.example.test:443"}},
		"IPv6 literal not shortest":   {{Kind: ClaimOrigin, Value: "https://[2001:db8:0:0:0:0:0:1]:443"}},
		"IPv6 literal in capitals":    {{Kind: ClaimOrigin, Value: "https://[2001:DB8::1]:443"}},
		"user information":            {{Kind: ClaimOrigin, Value: "https://user:secret@registry.example.test:443"}},
		"path":                        {{Kind: ClaimOrigin, Value: "https://registry.example.test:443/v2/"}},
		"query":                       {{Kind: ClaimOrigin, Value: "https://registry.example.test:443?token=secret"}},
		"fragment":                    {{Kind: ClaimOrigin, Value: "https://registry.example.test:443#x"}},
		"over the limit":              {{Kind: ClaimOrigin, Value: "https://" + nameOf(cw.MaxClaimBytes) + ":443"}},
	} {
		require.False(t, admitsTarget(claims), name)
	}
}
