package contract

import (
	"slices"
	"strings"
)

// FactsFormat is the format name of a plugin's facts file, as schema/contract/facts/v1.json spells it.
const FactsFormat = "omniview.plugin-facts/v1"

// FactsFile is the name of the facts file at the root of a plugin archive.
const FactsFile = "contract.json"

// MaxFactItems is the most items that the facts of one plugin may list, over all its surfaces. A plugin that uses a
// surface lists the items it uses, so the bound is the size of the largest surface, and a document of this many items
// is already above MaxIndexBytes.
const MaxFactItems = 16384

const (
	maxPluginIDBytes = 63
	maxBinaries      = 64
	maxPlatformBytes = 32
	sha256HexBytes   = 64
)

// Plugin names a plugin and the version of it that was checked.
type Plugin struct {
	ID      string `json:"id"`
	Version string `json:"version"`
}

// Built is the build record: what built the binary. A data-only or UI-only plugin has none.
type Built struct {
	// SDK is the SDK module version from the Go build info, or (devel).
	SDK string `json:"sdk,omitempty"`
	// SDKIndex is the digest of the SDK index the plugin was built against.
	SDKIndex   string `json:"sdkIndex,omitempty"`
	Go         string `json:"go,omitempty"`
	Runtime    string `json:"runtime,omitempty"`
	Kit        string `json:"kit,omitempty"`
	VitePreset string `json:"vitePreset,omitempty"`
}

// Binary is one binary of the archive.
type Binary struct {
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	SHA256 string `json:"sha256"`
}

// Use is one surface that a plugin uses: the items it lists, and the revision it needs, which is the highest since over
// the items. Neither is trusted: Check compares the items with the index.
type Use struct {
	Surface  string   `json:"surface"`
	Required int      `json:"required"`
	Items    []string `json:"items"`
	// Digest is reserved for the digest of a requested scope set.
	Digest string `json:"digest,omitempty"`
}

// Offer is a plugin-owned surface that the plugin serves to other plugins.
type Offer struct {
	Surface  string `json:"surface"`
	Revision int    `json:"revision"`
}

// Facts is contract.json of a plugin archive: what the plugin uses and offers. Written by the build, never typed. A
// Facts with no Format is the absence of facts, as NoFacts builds it.
type Facts struct {
	Format         string   `json:"format"`
	Plugin         Plugin   `json:"plugin"`
	Built          *Built   `json:"built,omitempty"`
	ManifestDigest string   `json:"manifestDigest,omitempty"`
	Binaries       []Binary `json:"binaries,omitempty"`
	Uses           []Use    `json:"uses"`
	Offers         []Offer  `json:"offers,omitempty"`
}

// NoFacts is the facts of a plugin that has none: an archive with no contract.json, or a plugin built before facts
// existed. Check answers K007 for it, which is information and never a refusal.
func NoFacts(plugin Plugin) Facts { return Facts{Plugin: plugin} }

// ParseFacts reads a facts file that came from a plugin archive. It is read as an index is: through the size cap, with
// the exact member names, none twice, one value, every required member there and none null; then ValidateFacts. The
// errors are fixed sentences that hold none of the document.
func ParseFacts(data []byte) (Facts, error) {
	var facts Facts
	if err := decodeStrict(data, &facts, MaxIndexBytes); err != nil {
		return Facts{}, err
	}
	if err := ValidateFacts(facts); err != nil {
		return Facts{}, err
	}
	return facts, nil
}

// MarshalFacts writes facts as contract.json holds them: validated as ValidateFacts does it, the uses in the order of
// their surfaces and each one's items in the order of their keys, two-space indentation and a final newline, an empty
// list as [] and never null. Facts that ParseFacts would refuse, for their values or their size, are refused. The
// facts given are not changed.
func MarshalFacts(facts Facts) ([]byte, error) {
	if err := ValidateFacts(facts); err != nil {
		return nil, err
	}
	uses := make([]Use, len(facts.Uses))
	for i, use := range facts.Uses {
		use.Items = append([]string{}, use.Items...)
		slices.Sort(use.Items)
		uses[i] = use
	}
	slices.SortFunc(uses, func(a, b Use) int { return strings.Compare(a.Surface, b.Surface) })
	facts.Uses = uses
	out, err := marshal(facts)
	if err != nil {
		return nil, err
	}
	if len(out) > MaxIndexBytes {
		return nil, ErrIndexTooLarge
	}
	return out, nil
}

// ValidateFacts checks the values of facts that another build wrote, before anything uses them: the format; the
// plugin's id and version; the build record; the digests and binaries; at most MaxSurfaces surfaces, each an id of the
// format, once, with a revision in range and at most MaxFactItems items in all, each a key of the format, once; and
// the offers. The error names the check and holds nothing of the facts.
func ValidateFacts(facts Facts) error {
	switch {
	case facts.Format != FactsFormat:
		return invalid("the facts are not of the plugin facts format")
	case !validPlugin(facts.Plugin):
		return invalid("the plugin id or version is not fit")
	case len(facts.Uses) > MaxSurfaces || len(facts.Offers) > MaxSurfaces || len(facts.Binaries) > maxBinaries:
		return invalid("the facts hold too many entries")
	case facts.ManifestDigest != "" && !validDigest(facts.ManifestDigest):
		return invalid("the manifest digest is not a sha256 digest")
	}
	if facts.Built != nil {
		if err := validateBuilt(*facts.Built); err != nil {
			return err
		}
	}
	for i, binary := range facts.Binaries {
		if !validBinary(binary) {
			return invalid("a binary is not a platform and a sha256 digest")
		}
		for _, earlier := range facts.Binaries[:i] {
			if earlier.OS == binary.OS && earlier.Arch == binary.Arch {
				return invalid("a platform has two binaries")
			}
		}
	}
	if err := validateUses(facts.Uses); err != nil {
		return err
	}
	return validateOffers(facts.Offers)
}

func validateUses(uses []Use) error {
	total := 0
	for i, use := range uses {
		switch {
		case !validID(use.Surface):
			return invalid("a surface is not owner/name@major")
		case use.Required < 0 || use.Required > maxRevision:
			return invalid("a required revision is out of range")
		case use.Digest != "" && !validDigest(use.Digest):
			return invalid("a use digest is not a sha256 digest")
		case len(use.Items) > MaxFactItems:
			return invalid("the facts list too many items")
		}
		if total += len(use.Items); total > MaxFactItems {
			return invalid("the facts list too many items")
		}
		if err := validateItems(use.Items); err != nil {
			return err
		}
		for _, earlier := range uses[:i] {
			if earlier.Surface == use.Surface {
				return invalid("a surface is used twice")
			}
		}
	}
	return nil
}

// validateItems checks the keys a plugin lists for one surface: keys of the format, none of the kind that only an index
// may hold (negotiated:, the marker of a trait: it is metadata the generator writes, not an item to use), none twice.
func validateItems(items []string) error {
	for _, key := range items {
		if !ValidKey(key) {
			return invalid("an item key is not a kind prefix and a name")
		}
		if strings.HasPrefix(key, NegotiatedKind+":") {
			return invalid("an item key is of the kind that only an index may hold")
		}
	}
	if !strictlyAscending(items) {
		return invalid("an item is listed twice")
	}
	return nil
}

func validateOffers(offers []Offer) error {
	for i, offer := range offers {
		switch {
		case !validID(offer.Surface):
			return invalid("an offered surface is not owner/name@major")
		case offer.Revision < 0 || offer.Revision > maxRevision:
			return invalid("an offered revision is out of range")
		}
		for _, earlier := range offers[:i] {
			if earlier.Surface == offer.Surface {
				return invalid("a surface is offered twice")
			}
		}
	}
	return nil
}

// strictlyAscending is whether a list of keys has none twice. A list that is in order is checked by its neighbours; one
// that is not is sorted as a copy.
func strictlyAscending(keys []string) bool {
	if slices.IsSorted(keys) {
		for i := 1; i < len(keys); i++ {
			if keys[i-1] == keys[i] {
				return false
			}
		}
		return true
	}
	sorted := slices.Clone(keys)
	slices.Sort(sorted)
	return len(slices.Compact(sorted)) == len(keys)
}

func validPlugin(plugin Plugin) bool {
	return validPluginID(plugin.ID) && printableASCII(plugin.Version, maxTextBytes)
}

// validPluginID is the id of the facts schema: lower-case letters, digits, dot, underscore and hyphen, starting with a
// letter or digit, at most 63 bytes.
func validPluginID(id string) bool {
	if len(id) == 0 || len(id) > maxPluginIDBytes {
		return false
	}
	for i := range len(id) {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case i > 0 && (c == '.' || c == '_' || c == '-'):
		default:
			return false
		}
	}
	return true
}

func validateBuilt(built Built) error {
	for _, text := range []string{built.SDK, built.Go, built.Runtime, built.Kit, built.VitePreset} {
		if text != "" && !printableASCII(text, maxTextBytes) {
			return invalid("the build record holds text that is not fit")
		}
	}
	switch {
	case built.SDK != "" && !validSDKVersion(built.SDK):
		return invalid("the build record's sdk is not a module version")
	case built.Go != "" && (!strings.HasPrefix(built.Go, "go") || len(built.Go) <= 2 || !isDigit(built.Go[2])):
		return invalid("the build record's go is not a Go version")
	case built.SDKIndex != "" && !validDigest(built.SDKIndex):
		return invalid("the build record's index digest is not a sha256 digest")
	}
	return nil
}

// validSDKVersion is a Go module version, v<major>.<minor>.<patch> with anything after, or (devel).
func validSDKVersion(version string) bool {
	if version == "(devel)" {
		return true
	}
	rest, found := strings.CutPrefix(version, "v")
	if !found {
		return false
	}
	for range 2 {
		digits, after, split := strings.Cut(rest, ".")
		if !split || !allDigits(digits) {
			return false
		}
		rest = after
	}
	return rest != "" && isDigit(rest[0])
}

func allDigits(text string) bool {
	if text == "" {
		return false
	}
	for i := range len(text) {
		if !isDigit(text[i]) {
			return false
		}
	}
	return true
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func validBinary(binary Binary) bool {
	return platformText(binary.OS, false) && platformText(binary.Arch, true) && validHexDigest(binary.SHA256)
}

// validHexDigest is a sha256 digest in lower-case hex, with no prefix.
func validHexDigest(text string) bool {
	return len(text) == sha256HexBytes && strings.Trim(text, "0123456789abcdef") == ""
}

// platformText is lower-case letters and digits, and for an architecture also underscores.
func platformText(text string, underscore bool) bool {
	if text == "" || len(text) > maxPlatformBytes {
		return false
	}
	for i := range len(text) {
		c := text[i]
		if (c < 'a' || c > 'z') && !isDigit(c) && (!underscore || c != '_') {
			return false
		}
	}
	return true
}
