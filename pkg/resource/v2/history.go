package resourcev2

import (
	"strings"
	"unicode/utf8"
)

// Resource history. A host that keeps history records the observed state of
// resources over time: identity, relationships and timestamps, plus the labels
// and the declared facts of each object. A plugin never has to ask the user what
// is safe to record. It declares what it knows once, in its catalog, with
// ResourceType.History and FactField.Track; the host applies the declaration, and
// a plugin that declares nothing gets defaults that are safe. A host never
// records a record's body for history, and nothing declared here licenses it to.
//
// The declarations travel only to a host that announced
// FeatureHistoryDeclarations, so a host that predates them is never sent a field
// its strict admission would refuse.

// Bounds of the history declarations and of the labels they judge. Text bounds
// count UTF-8 bytes.
const (
	MaxHistoryLabelPatterns   = 32  // withheld-label patterns per resource type
	MaxHistoryPatternBytes    = 128 // one label-key pattern
	MaxHistoryLabelKeyBytes   = 512 // a longer key is not recorded
	MaxHistoryLabelValueBytes = 256 // a longer value is not recorded
)

// HistoryPolicy declares, for one resource type, what a host that keeps resource
// history may record of it. Declare only what you know; every part has a safe
// default, and the user is never asked to maintain a list of what may be
// recorded.
//
// A nil History declares nothing, and so does an empty one. The type is then not
// sensitive, its labels are recorded unless the guard of LabelDisposition
// withholds them, and each declared fact is recorded as its FactField says. That
// is safe because a host records an attribute of a type only if the plugin
// declared it as a fact (the plugin wrote an extractor to emit it), records no
// body, and withholds a label whose key or value looks like a credential.
//
// Declare Sensitive for a type that holds credentials, secret material or
// arbitrary user configuration, and WithholdLabelValues for label keys whose
// values are secret, personal or volatile on a type that is otherwise fine to
// record:
//
//	secret.History = &resourcev2.HistoryPolicy{Sensitive: true}
//	service.History = &resourcev2.HistoryPolicy{
//		WithholdLabelValues: []string{"owner", "example.com/contact-*", "*-hash"},
//	}
//
// The declaration is evidence of what the plugin allows, never authority or
// permission, and a plugin sends it only to a host that announced
// FeatureHistoryDeclarations. A host applies the declaration it read last, from
// the next observation on.
type HistoryPolicy struct {
	// Sensitive marks a type whose labels and facts must never be recorded:
	// credentials, secret material, arbitrary user configuration. A host records
	// of such a type only what identifies and relates it: its identity, its
	// relationships (the links its observations carry included, each with the
	// relation and Direction it states, without its facts) and its timestamps.
	// It records no label and no fact, whatever FactField.Track says.
	// An undeclared type is not sensitive.
	Sensitive bool `json:"sensitive,omitempty"`
	// WithholdLabelValues lists label-key patterns whose values a host must not
	// record: it records the key and not the value. Use it for keys that carry a
	// secret, personal data or a value that churns, such as "owner" or "*-hash".
	// It adds to the built-in guard and never replaces it: a host withholds a
	// credential-like value whatever this lists (see LabelDisposition).
	//
	// A pattern is a label key written as the object carries it, prefix included,
	// with a "*" at its start, its end or both: "owner", "example.com/*",
	// "*-hash", "*token*". A lone "*" matches every key. ASCII letters match in
	// either case. There is no other syntax: no regular expression and no "*"
	// inside a pattern. At most MaxHistoryLabelPatterns patterns of at most
	// MaxHistoryPatternBytes bytes each, without repeats.
	WithholdLabelValues []string `json:"withholdLabelValues,omitempty"`
	// RecordListings opts a type that has no update source in to being recorded
	// from each list it makes: a host that keeps history records the members of a
	// complete list as a snapshot, and the time between two lists shows as a gap
	// in which the history claims nothing, so an object that is absent from a
	// list that failed or was cut is never recorded as deleted. A type that has an
	// update source is recorded from it, and ignores this. A plugin sends it only
	// to a host that announced FeatureLinkKeys.
	RecordListings bool `json:"recordListings,omitempty"`
}

// LabelDisposition is what a host that keeps history records of one label. The
// zero value is the safest.
type LabelDisposition uint8

const (
	// LabelDrop records nothing of the label, neither its key nor its value.
	LabelDrop LabelDisposition = iota
	// LabelKeyOnly records the key, so history shows that the object carries the
	// label, and not the value. A host may also record that the value changed,
	// but never the value or anything derived from it, such as a hash.
	LabelKeyOnly
	// LabelRecord records the key and the value.
	LabelRecord
)

// LabelDisposition says what a host that keeps history records of one label of
// an object of the type that declared p. A nil p declares nothing. It is a pure
// function of its arguments and allocates nothing, so every host that applies it
// records the same. In order:
//
//  1. A sensitive type records no label: LabelDrop.
//  2. A key that is empty, longer than MaxHistoryLabelKeyBytes, not valid UTF-8
//     or holding a control character is no label worth keeping: LabelDrop.
//  3. A key that matches WithholdLabelValues, or that names a credential (it
//     contains password, passwd, passphrase, secret, token, credential, apikey,
//     api-key, api_key, private-key, private_key, privatekey, access-key,
//     access_key, accesskey, bearer, basicauth, connection-string,
//     connection_string or connectionstring, in either case) keeps its key and
//     loses its value: LabelKeyOnly.
//  4. A value longer than MaxHistoryLabelValueBytes, not valid UTF-8, holding a
//     control character or shaped like a credential keeps its key and loses its
//     value: LabelKeyOnly. Credential shapes are a well-known token prefix
//     (GitHub, GitLab, Slack, Stripe, Google, npm, Docker Hub, Vault, SendGrid),
//     an AWS access key ID, a JSON Web Token, PEM armor, a "bearer " credential,
//     a URL with credentials before its host, and "password=", "secret=",
//     "token=" and the like assigned inside the value.
//  5. Anything else: LabelRecord.
//
// Rules 3 and 4 are a safety net for the accident of a credential in a label, not
// a promise: they recognize what looks like a credential, and no heuristic finds
// every one. The declaration is the control: Sensitive for a type, and
// WithholdLabelValues for a key. An ordinary Kubernetes label (a value of up to
// 63 letters, digits and "-_.") is recorded with its value: app, tier,
// pod-template-hash and app.kubernetes.io/* are what selectors match on.
func (p *HistoryPolicy) LabelDisposition(key, value string) LabelDisposition {
	if p != nil && p.Sensitive {
		return LabelDrop
	}
	if key == "" || !printableText(key, MaxHistoryLabelKeyBytes) {
		return LabelDrop
	}
	if p != nil {
		for _, pattern := range p.WithholdLabelValues {
			if matchLabelPattern(pattern, key) {
				return LabelKeyOnly
			}
		}
	}
	if namesCredential(key) || !printableText(value, MaxHistoryLabelValueBytes) || credentialShaped(value) {
		return LabelKeyOnly
	}
	return LabelRecord
}

// printableText reports whether s is valid UTF-8 without control characters and
// within limit bytes.
func printableText(s string, limit int) bool {
	if len(s) > limit || !utf8.ValidString(s) {
		return false
	}
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

// credentialWords are the words that make a label key name a credential, in lower case.
var credentialWords = [...]string{
	"password", "passwd", "passphrase", "secret", "token", "credential",
	"apikey", "api-key", "api_key", "private-key", "private_key", "privatekey",
	"access-key", "access_key", "accesskey", "bearer", "basicauth",
	"connection-string", "connection_string", "connectionstring",
}

func namesCredential(key string) bool {
	for _, word := range credentialWords {
		if containsFold(key, word) {
			return true
		}
	}
	return false
}

// credentialPrefixes are the beginnings of well-known credential formats. Each
// counts only with at least minCredentialTail characters after it, so a name that
// merely starts alike is not mistaken for one.
var credentialPrefixes = [...]string{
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
	minCredentialTail = 16
	minBearerTail     = 8
)

// credentialShaped reports whether a label value looks like a credential.
func credentialShaped(value string) bool {
	for _, prefix := range credentialPrefixes {
		if strings.HasPrefix(value, prefix) && len(value)-len(prefix) >= minCredentialTail {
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
	case hasPrefixFold(value, "bearer ") && len(value) >= len("bearer ")+minBearerTail:
		return true
	}
	return urlWithUserinfo(value) || assignsCredential(value)
}

// awsAccessKeyID reports whether v is an AWS access key ID: AKIA or ASIA and 16
// upper-case letters or digits.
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

// googleAPIKey reports whether v is a Google API key: AIza and 35 letters,
// digits, "-" or "_".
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

// assignsCredential reports whether v assigns a credential word inside itself,
// as a connection string or a query does: "password=...", "token: ...". A value
// with neither "=" nor ":", which is every ordinary Kubernetes label value, is
// not searched.
func assignsCredential(v string) bool {
	if !strings.ContainsAny(v, "=:") {
		return false
	}
	for _, word := range credentialWords {
		for i := 0; i+len(word) < len(v); i++ {
			if next := v[i+len(word)]; (next == '=' || next == ':') && equalFold(v[i:i+len(word)], word) {
				return true
			}
		}
	}
	return false
}

// matchLabelPattern reports whether a label key matches a pattern: exact,
// "prefix*", "*suffix", "*contains*" or "*". ASCII letters match in either case.
// It is meant for patterns that validateLabelPattern admits, and reads any other
// as a literal.
func matchLabelPattern(pattern, key string) bool {
	if pattern == "*" {
		return true
	}
	front, back := strings.HasPrefix(pattern, "*"), strings.HasSuffix(pattern, "*")
	switch {
	case front && back && len(pattern) > 1:
		return containsFold(key, pattern[1:len(pattern)-1])
	case front:
		return hasSuffixFold(key, pattern[1:])
	case back:
		return hasPrefixFold(key, pattern[:len(pattern)-1])
	}
	return equalFold(key, pattern)
}

func lowerASCII(c byte) byte {
	if c >= 'A' && c <= 'Z' {
		return c + 'a' - 'A'
	}
	return c
}

// equalFold compares ASCII letters without regard to case and every other byte exactly.
func equalFold(a, b string) bool {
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

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && equalFold(s[:len(prefix)], prefix)
}

func hasSuffixFold(s, suffix string) bool {
	return len(s) >= len(suffix) && equalFold(s[len(s)-len(suffix):], suffix)
}

func containsFold(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if equalFold(s[i:i+len(sub)], sub) {
			return true
		}
	}
	return false
}

// FactTrack says what a host that keeps resource history does with one declared
// fact, wherever the fact appears: on the object, on its parts and on its links.
// Choose it by how the fact behaves.
type FactTrack string

const (
	// FactTrackChanges records every change of the value with its time, so
	// history can show the value at any moment and when it changed. Use it for a
	// fact that changes a few times in an object's life and whose changes people
	// look for: a phase, an image, a desired replica count, a chart version.
	FactTrackChanges FactTrack = "changes"
	// FactTrackLatest keeps only the latest value, overwritten in place. A change
	// of the value does not start a new version of the object, and a version that
	// ends for another reason keeps the last value it saw. Use it for a counter or
	// a gauge that moves often and is worth having as last known context but not
	// as a timeline, such as a restart count. It is the default, because it cannot
	// flood history however often the value changes.
	FactTrackLatest FactTrack = "latest"
	// FactTrackNone never records the fact. Use it for a fact that is only shown
	// (an icon URL), that never changes (it restates the type), or that is too
	// volatile or too large to be worth keeping.
	FactTrackNone FactTrack = "none"
)

// Tracking reports what a host that keeps history does with the fact: Track, or
// FactTrackLatest when it is empty. It does not know the type; for the answer
// that also honors a sensitive type, use ResourceType.FactTracking.
func (f FactField) Tracking() FactTrack {
	if f.Track == "" {
		return FactTrackLatest
	}
	return f.Track
}

// FactTracking reports what a host that keeps history records of the named fact
// of this type, so every host reads the declarations the same way. It is
// FactTrackNone for every fact of a sensitive type and for a name the type does
// not declare, and otherwise the Tracking of the declared fact.
func (t ResourceType) FactTracking(name string) FactTrack {
	if t.History != nil && t.History.Sensitive {
		return FactTrackNone
	}
	for i := range t.Facts {
		if t.Facts[i].Name == name {
			return t.Facts[i].Tracking()
		}
	}
	return FactTrackNone
}

func validFactTrack(track FactTrack) bool {
	switch track {
	case "", FactTrackChanges, FactTrackLatest, FactTrackNone:
		return true
	}
	return false
}

// validateHistory checks a type's history declaration: bounded and without repeats.
func validateHistory(p *HistoryPolicy) error {
	if p == nil {
		return nil
	}
	if len(p.WithholdLabelValues) > MaxHistoryLabelPatterns {
		return limited("history declares too many label patterns")
	}
	if err := admission(p); err != nil {
		return err
	}
	for i, pattern := range p.WithholdLabelValues {
		if err := validateLabelPattern(pattern); err != nil {
			return err
		}
		for _, previous := range p.WithholdLabelValues[:i] {
			if equalFold(previous, pattern) {
				return invalid("duplicate history label pattern")
			}
		}
	}
	return nil
}

// validateLabelPattern admits a label-key pattern: bounded printable text that is
// a literal with an optional "*" at its start, its end or both, or "*" alone.
func validateLabelPattern(pattern string) error {
	if len(pattern) > MaxHistoryPatternBytes {
		return limited("history label pattern exceeds its byte limit")
	}
	if err := text(pattern, true); err != nil {
		return err
	}
	if !printableText(pattern, MaxHistoryPatternBytes) {
		return invalid("history label pattern contains a control character")
	}
	literal := strings.TrimSuffix(strings.TrimPrefix(pattern, "*"), "*")
	if strings.Contains(literal, "*") || literal == "" && pattern != "*" {
		return invalid("history label pattern allows * only at its start or its end")
	}
	return nil
}
