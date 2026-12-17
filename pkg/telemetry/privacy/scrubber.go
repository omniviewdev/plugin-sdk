// Package privacy holds the hub's privacy machinery: a free-text Scrubber for
// error messages, stack traces and log bodies; a Pseudonymizer that turns local
// identifiers into stable, local-only HMAC refs; count and duration buckets;
// and PolicyExporter, an OTel span exporter wrapper that enforces the
// registry and the consent level before anything is uploaded.
//
// Contract mapping: principle 4 (never ship raw identifiers), section 3
// (pseudonym key), section 5 (buckets and data classes), section 2 (levels).
package privacy

import (
	"net"
	"os"
	"os/user"
	"regexp"
	"strings"
	"unicode/utf8"
)

// Placeholders written by the Scrubber. They are fixed strings so output is
// deterministic and grouping by message still works after scrubbing.
const (
	PlaceholderUser       = "<user>"
	PlaceholderHost       = "<host>"
	PlaceholderEmail      = "<email>"
	PlaceholderIP         = "<ip>"
	PlaceholderToken      = "<token>"
	PlaceholderJWT        = "<jwt>"
	PlaceholderAWSKey     = "<aws-key>"
	PlaceholderEKSCluster = "<eks-cluster>"
	PlaceholderGKECluster = "<gke-cluster>"
	PlaceholderAKSCluster = "<aks-cluster>"
	PlaceholderARN        = "<arn>"
	PlaceholderHex        = "<hex>"
	PlaceholderBlob       = "<blob>"
	PlaceholderRedacted   = "<redacted>"
	PlaceholderUUID       = "<uuid>"
)

// rule is one scrubbing step. Either repl (regexp expansion) or fn is used.
type rule struct {
	name string
	re   *regexp.Regexp
	repl string
	fn   func(match string) string
	// hint is a cheap prefilter on the input and its lower-cased copy; the
	// regexp only runs when it reports true. nil means always run.
	hint func(s, lower string) bool
}

func has(subs ...string) func(s, lower string) bool {
	return func(s, _ string) bool {
		for _, x := range subs {
			if strings.Contains(s, x) {
				return true
			}
		}
		return false
	}
}

func hasLower(subs ...string) func(s, lower string) bool {
	return func(_, lower string) bool {
		for _, x := range subs {
			if strings.Contains(lower, x) {
				return true
			}
		}
		return false
	}
}

// Scrubber removes identifying data from free text. The zero value is not
// usable; build one with NewScrubber. A Scrubber is safe for concurrent use.
//
// What it replaces (in order):
//
//   - URLs: scheme kept, everything else becomes <host> (https://<host>)
//   - JWTs, "Bearer x", AWS access keys, GitHub/GitLab/Slack tokens,
//     key=value secrets (password=, token=, api_key=, client_secret=, ...)
//   - EKS cluster ARNs (arn:aws:eks:region:account:cluster/name), other ARNs,
//     GKE contexts (gke_project_zone_cluster), AKS-style contexts
//   - home directories: /Users/x, /home/x, C:\Users\x (any drive, either
//     slash, JSON-escaped backslashes) keep their structure with <user>
//   - e-mail addresses, IPv4 (octets checked), IPv6 (net.ParseIP checked)
//   - UUIDs, hex blobs of 32+ chars, base64-like blobs of 40+ chars with mixed
//     character classes
//   - optional literals (the local user name and host name) from
//     WithLocalIdentity or WithLiteral
//
// Scrub is idempotent: Scrub(Scrub(s)) == Scrub(s).
type Scrubber struct {
	rules    []rule
	literals []literal
	maxLen   int
}

type literal struct {
	re          *regexp.Regexp
	placeholder string
}

// replace substitutes l's placeholder for every whole-word occurrence of its
// value in in, except where the occurrence is the inside of a placeholder
// ("user" in "<user>"), so the result can be scrubbed again unchanged.
func (l literal) replace(in string) string {
	idx := l.re.FindAllStringSubmatchIndex(in, -1)
	if idx == nil {
		return in
	}
	var b strings.Builder
	last := 0
	for _, m := range idx {
		// m[2:4] is the leading separator and m[4:6] the trailing one; the value lies between.
		valStart, valEnd := m[3], m[4]
		if in[m[2]:m[3]] == "<" && in[m[4]:m[5]] == ">" &&
			isPlaceholder("<"+strings.ToLower(in[valStart:valEnd])+">") {
			continue
		}
		b.WriteString(in[last:valStart])
		b.WriteString(l.placeholder)
		last = valEnd
	}
	b.WriteString(in[last:])
	return b.String()
}

// isPlaceholder reports whether s is one of the Scrubber's placeholders.
func isPlaceholder(s string) bool {
	switch s {
	case PlaceholderUser, PlaceholderHost, PlaceholderEmail, PlaceholderIP, PlaceholderToken, PlaceholderJWT,
		PlaceholderAWSKey, PlaceholderEKSCluster, PlaceholderGKECluster, PlaceholderAKSCluster, PlaceholderARN,
		PlaceholderHex, PlaceholderBlob, PlaceholderRedacted, PlaceholderUUID:
		return true
	}
	return false
}

// Option configures a Scrubber.
type Option func(*Scrubber)

// WithLiteral replaces whole-word occurrences of value (case-insensitive) with
// placeholder. Values shorter than 3 characters are ignored to avoid wrecking
// ordinary text.
func WithLiteral(value, placeholder string) Option {
	return func(s *Scrubber) {
		if len(value) < minLiteralLen {
			return
		}
		re := regexp.MustCompile(`(?i)(^|[^A-Za-z0-9_])` + regexp.QuoteMeta(value) + `($|[^A-Za-z0-9_])`)
		s.literals = append(s.literals, literal{re: re, placeholder: placeholder})
	}
}

// WithLocalIdentity adds the current user name, the base name of the home
// directory and the machine's host name as literals.
func WithLocalIdentity() Option {
	return func(s *Scrubber) {
		if u, err := user.Current(); err == nil {
			name := u.Username
			if i := strings.LastIndexAny(name, `\/`); i >= 0 { // DOMAIN\user
				name = name[i+1:]
			}
			WithLiteral(name, PlaceholderUser)(s)
		}
		if h, err := os.UserHomeDir(); err == nil {
			base := h
			if i := strings.LastIndexAny(base, `\/`); i >= 0 {
				base = base[i+1:]
			}
			WithLiteral(base, PlaceholderUser)(s)
		}
		if h, err := os.Hostname(); err == nil {
			WithLiteral(h, PlaceholderHost)(s)
			if i := strings.IndexByte(h, '.'); i > 0 {
				WithLiteral(h[:i], PlaceholderHost)(s)
			}
		}
	}
}

// WithMaxLen truncates input (on a rune boundary) before scrubbing. Zero
// disables truncation. The default is 64 KiB.
func WithMaxLen(n int) Option { return func(s *Scrubber) { s.maxLen = n } }

// WithRule appends a custom rule (applied after the built-in ones).
func WithRule(name string, re *regexp.Regexp, repl string) Option {
	return func(s *Scrubber) { s.rules = append(s.rules, rule{name: name, re: re, repl: repl}) }
}

// DefaultMaxLen is the default input cap of a Scrubber.
const DefaultMaxLen = 64 << 10

const (
	// maxPasses bounds the fixpoint loop in Scrub.
	maxPasses = 4
	// minLiteralLen is the shortest literal WithLiteral accepts.
	minLiteralLen = 3
	// Blob heuristics: distinct characters required, and characters per slash allowed.
	blobMinDistinct   = 16
	blobCharsPerSlash = 16
)

// NewScrubber returns a Scrubber with the built-in rules plus opts.
func NewScrubber(opts ...Option) *Scrubber {
	s := &Scrubber{rules: builtinRules(), maxLen: DefaultMaxLen}
	for _, o := range opts {
		o(s)
	}
	return s
}

// Scrub scrubs s with a default Scrubber (built-in rules, no literals). The
// rules' regexps are compiled once per process, so this is cheap to call.
func Scrub(s string) string { return NewScrubber().Scrub(s) }

// Scrub returns s with identifying data replaced by placeholders.
func (s *Scrubber) Scrub(in string) string {
	out, _ := s.ScrubTruncated(in)
	return out
}

// MaxLen returns the input cap (0: none).
func (s *Scrubber) MaxLen() int { return s.maxLen }

// ScrubTruncated is Scrub that also reports whether text was cut off to
// respect the length cap (the input was longer than MaxLen, or placeholders
// made the scrubbed text longer than MaxLen).
func (s *Scrubber) ScrubTruncated(in string) (string, bool) {
	if in == "" {
		return in, false
	}
	truncated := false
	prepare := func(x string) string {
		if s.maxLen > 0 && len(x) > s.maxLen {
			x, truncated = truncateRunes(x, s.maxLen), true
		}
		if !utf8.ValidString(x) {
			x = strings.ToValidUTF8(x, "\uFFFD")
		}
		return x
	}
	// Apply the cap and the rules to a fixpoint (bounded). One pass is almost
	// always enough; the loop makes idempotence a guarantee instead of a
	// property of the rule order, also when a placeholder pushes the text
	// past the cap.
	out := in
	for range maxPasses {
		next := s.pass(prepare(out))
		if next == out {
			break
		}
		out = next
	}
	return out, truncated
}

func (s *Scrubber) pass(in string) string {
	out := in
	lower := strings.ToLower(in)
	for _, r := range s.rules {
		if r.hint != nil && !r.hint(out, lower) {
			continue
		}
		if r.fn != nil {
			out = r.re.ReplaceAllStringFunc(out, r.fn)
		} else {
			out = r.re.ReplaceAllString(out, r.repl)
		}
	}
	for _, l := range s.literals {
		// Two passes so adjacent matches sharing a separator are both replaced.
		out = l.replace(l.replace(out))
	}
	return out
}

func truncateRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// BlockedValuePatterns returns RE2 patterns for high-confidence secrets and
// identifiers. The codegen emits them as the relay's blocked_values so the
// relay redacts what a buggy client might still send.
func BlockedValuePatterns() []string {
	return []string{
		reJWT.String(),
		reAWSKey.String(),
		reGitHub.String(),
		reEKS.String(),
		reGKE.String(),
		reEmail.String(),
		reHomeUnix.String(),
	}
}

var (
	reURL    = regexp.MustCompile(`\b([A-Za-z][A-Za-z0-9+.\-]{1,15})://[^\s"'<>]+`)
	reJWT    = regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{5,}\.[A-Za-z0-9_\-]{5,}\.[A-Za-z0-9_\-]*`)
	reBearer = regexp.MustCompile(`(?i)\b(bearer|basic)\s+[A-Za-z0-9._~+/=\-]{8,}`)
	reAWSKey = regexp.MustCompile(`\b(?:AKIA|ASIA|AIDA|AROA)[A-Z0-9]{16}\b`)
	reGitHub = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{30,}|github_pat_[A-Za-z0-9_]{22,}` +
		`|glpat-[A-Za-z0-9_\-]{20,}|xox[abposr]-[A-Za-z0-9\-]{10,})`)
	// reKV matches key=value secrets: key: value, key="value", 'key': 'value',
	// JSON {"key":"value"} and JSON inside a JSON string {\"key\":\"value\"}.
	// The value alternatives are, in order: a value quoted with \" (escaped
	// quotes and backslashes inside it are doubly escaped), a "quoted" or
	// 'quoted' value with backslash escapes, and a bare word.
	reKV = regexp.MustCompile(`(?i)\b((?:[a-z0-9_\-]*(?:password|passwd|secret|token|api[_\-]?key` +
		`|access[_\-]?key|private[_\-]?key|credential)s?))(\\?["']?\s*[=:]\s*)` +
		`(\\"(?:[^"\\]|\\\\\\\\|\\\\\\"|\\\\[^"\\])*\\"` +
		`|"(?:[^"\\]|\\.)*"|'(?:[^'\\]|\\.)*'|[^\s,;&]+)`)
	reEKS      = regexp.MustCompile(`\barn:aws[a-z\-]*:eks:[a-z0-9\-]+:\d{12}:cluster/[A-Za-z0-9._\-]+`)
	reARN      = regexp.MustCompile(`\barn:aws[a-z\-]*:[a-z0-9\-]+:[a-z0-9\-]*:\d{12}:[^\s"'<>,;]+`)
	reGKE      = regexp.MustCompile(`\bgke_[A-Za-z0-9\-]+_[a-z0-9\-]+_[A-Za-z0-9._\-]+`)
	reAKS      = regexp.MustCompile(`\b(?:aks|azure)[_\-][A-Za-z0-9\-]+_[A-Za-z0-9\-]+_[A-Za-z0-9._\-]+`)
	reHomeUnix = regexp.MustCompile(`(/(?:Users|home))/([^/\s"'<>:]+)`)
	reHomeWin  = regexp.MustCompile(`(?i)\b([A-Z]:)(\\\\|\\|/)(Users|Documents and Settings)(\\\\|\\|/)([^\\/\s"'<>:]+)`)
	reEmail    = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	reIPv4     = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)
	reIPv6     = regexp.MustCompile(`(?i)[0-9a-f:]*:[0-9a-f:]*:[0-9a-f:.]*(?:%[0-9a-z]+)?`)
	reUUID     = regexp.MustCompile(`(?i)\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	reHex      = regexp.MustCompile(`\b[0-9a-fA-F]{32,}\b`)
	reBlob     = regexp.MustCompile(`[A-Za-z0-9+/_\-]{40,}={0,2}`)
)

func builtinRules() []rule {
	return []rule{
		{name: "url", re: reURL, hint: has("://"), fn: func(m string) string {
			i := strings.Index(m, "://")
			return m[:i] + "://" + PlaceholderHost
		}},
		{name: "jwt", re: reJWT, hint: has("eyJ"), repl: PlaceholderJWT},
		{name: "bearer", re: reBearer, hint: hasLower("bearer", "basic"), repl: "${1} " + PlaceholderToken},
		{name: "aws-key", re: reAWSKey, hint: has("AKIA", "ASIA", "AIDA", "AROA"), repl: PlaceholderAWSKey},
		{name: "vcs-token", re: reGitHub, hint: has("gh", "github_pat_", "glpat-", "xox"), repl: PlaceholderToken},
		{name: "kv-secret", re: reKV, hint: hasLower("pass", "secret", "token", "key", "credential"), fn: scrubKV},
		{name: "eks", re: reEKS, hint: has("arn:"), repl: PlaceholderEKSCluster},
		{name: "arn", re: reARN, hint: has("arn:"), repl: PlaceholderARN},
		{name: "gke", re: reGKE, hint: has("gke_"), repl: PlaceholderGKECluster},
		{name: "aks", re: reAKS, hint: hasLower("aks", "azure"), repl: PlaceholderAKSCluster},
		{name: "home-unix", re: reHomeUnix, hint: has("/Users/", "/home/"), fn: func(m string) string {
			sub := reHomeUnix.FindStringSubmatch(m)
			if sub[2] == PlaceholderUser {
				return m
			}
			return sub[1] + "/" + PlaceholderUser
		}},
		{name: "home-windows", re: reHomeWin, hint: hasLower("users", "documents and settings"), fn: func(m string) string {
			sub := reHomeWin.FindStringSubmatch(m)
			if sub[5] == PlaceholderUser {
				return m
			}
			return sub[1] + sub[2] + sub[3] + sub[4] + PlaceholderUser
		}},
		{name: "email", re: reEmail, hint: has("@"), repl: PlaceholderEmail},
		{name: "uuid", re: reUUID, hint: has("-"), repl: PlaceholderUUID},
		{name: "ipv4", re: reIPv4, hint: has("."), fn: func(m string) string {
			if ip := net.ParseIP(m); ip != nil && ip.To4() != nil {
				return PlaceholderIP
			}
			return m
		}},
		{name: "ipv6", re: reIPv6, hint: has(":"), fn: scrubIPv6},
		{name: "hex", re: reHex, repl: PlaceholderHex},
		{name: "blob", re: reBlob, fn: func(m string) string {
			if looksRandom(m) {
				return PlaceholderBlob
			}
			return m
		}},
	}
}

// scrubKV keeps the key and separator of a key=value secret and redacts the
// value, keeping its quotes so structured text (JSON) keeps its shape.
func scrubKV(m string) string {
	sub := reKV.FindStringSubmatch(m)
	val := sub[3]
	quote := ""
	for _, q := range []string{`\"`, `"`, `'`} {
		if len(val) >= 2*len(q) && strings.HasPrefix(val, q) && strings.HasSuffix(val, q) {
			quote = q
			break
		}
	}
	if strings.TrimSuffix(strings.TrimPrefix(val, quote), quote) == PlaceholderRedacted {
		return m
	}
	return sub[1] + sub[2] + quote + PlaceholderRedacted + quote
}

// scrubIPv6 validates a candidate with net.ParseIP and requires enough
// structure that C++/Rust "std::string" or Go "12:34:56" timestamps survive.
func scrubIPv6(m string) string {
	cand := m
	if i := strings.IndexByte(cand, '%'); i >= 0 { // drop a zone suffix (fe80::1%en0)
		cand = cand[:i]
	}
	// Trim punctuation that the candidate regex may have swallowed.
	trimmed := strings.TrimRight(cand, ":.")
	for _, c := range []string{cand, trimmed} {
		ip := net.ParseIP(c)
		if ip == nil || !strings.Contains(c, ":") {
			continue
		}
		if c == "::1" {
			return ipv6Replace(m, c)
		}
		groups, digit := 0, false
		for _, g := range strings.Split(c, ":") {
			if g != "" {
				groups++
			}
			if strings.ContainsAny(g, "0123456789") {
				digit = true
			}
		}
		if groups >= 3 || (groups >= 2 && digit) {
			return ipv6Replace(m, c)
		}
	}
	return m
}

// ipv6Replace replaces the address prefix c of match m and drops any zone.
func ipv6Replace(m, c string) string {
	rest := m[len(c):]
	if i := strings.IndexByte(rest, '%'); i >= 0 {
		rest = rest[:i]
	}
	return PlaceholderIP + rest
}

// looksRandom distinguishes key material from long identifiers and paths: it
// requires upper, lower and digit characters, many distinct characters, and
// few slashes.
func looksRandom(s string) bool {
	var up, lo, dig bool
	slashes := 0
	seen := map[rune]struct{}{}
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
			up = true
		case r >= 'a' && r <= 'z':
			lo = true
		case r >= '0' && r <= '9':
			dig = true
		case r == '/':
			slashes++
		}
		seen[r] = struct{}{}
	}
	return up && lo && dig && len(seen) >= blobMinDistinct && slashes*blobCharsPerSlash <= len(s)
}
