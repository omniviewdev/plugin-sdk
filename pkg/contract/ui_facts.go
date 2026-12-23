package contract

import (
	"encoding/json"
	"io/fs"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// UIFactsFormat is the format name of the facts a UI build writes, as schema/contract/ui-facts/v1.json spells it.
const UIFactsFormat = "omniview.ui-facts/v1"

const (
	// MaxUIFiles is the most files that the facts of one UI build may list.
	MaxUIFiles = 4096
	// MaxUIFactsBytes bounds a UI facts file before it is read: MaxUIFiles files do not fit under MaxIndexBytes.
	MaxUIFactsBytes = MaxSnapshotBytes

	uiAssetsPrefix = "assets/"
	maxPathBytes   = 512
)

// UIBuilt is the versions of what built the UI.
type UIBuilt struct {
	Runtime    string `json:"runtime,omitempty"`
	Kit        string `json:"kit,omitempty"`
	VitePreset string `json:"vitePreset,omitempty"`
}

// UIFile is one file that the build emitted under assets/.
type UIFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}

// UIFacts is ui-facts.json of a built UI: what the build read of itself, for the packager to make facts from.
type UIFacts struct {
	Format   string   `json:"format"`
	PluginID string   `json:"pluginId"`
	Built    UIBuilt  `json:"built"`
	Files    []UIFile `json:"files"`
	Uses     []Use    `json:"uses"`
}

// ParseUIFacts reads a UI facts file as ParseFacts reads a facts file: through MaxUIFactsBytes, with the exact member
// names, at most MaxUIFiles files, and then the checks of ValidateFacts on the id, the build versions and the uses.
// Each file is a path under assets/ with its sha256, listed once, and an optional member that is there holds a value.
// The errors are fixed sentences that hold none of the document.
func ParseUIFacts(data []byte) (UIFacts, error) {
	var facts UIFacts
	if err := decodeStrict(data, &facts, MaxUIFactsBytes); err != nil {
		return UIFacts{}, err
	}
	if err := validateUIFacts(facts); err != nil {
		return UIFacts{}, err
	}
	if err := validatePresent(data); err != nil {
		return UIFacts{}, err
	}
	return facts, nil
}

// validatePresent refuses an optional member that is there and empty, which the schema refuses and the decoded facts
// cannot tell from an absent one.
func validatePresent(data []byte) error {
	var present struct {
		Built map[string]string `json:"built"`
		Uses  []struct {
			Digest *string `json:"digest"`
		} `json:"uses"`
	}
	if err := json.Unmarshal(data, &present); err != nil {
		return ErrUnreadable
	}
	for _, version := range present.Built {
		if version == "" {
			return invalid("the build record holds an empty version")
		}
	}
	for _, use := range present.Uses {
		if use.Digest != nil && *use.Digest == "" {
			return invalid("a use digest is not a sha256 digest")
		}
	}
	return nil
}

func validateUIFacts(facts UIFacts) error {
	switch {
	case facts.Format != UIFactsFormat:
		return invalid("the facts are not of the UI facts format")
	case !validPluginID(facts.PluginID):
		return invalid("the plugin id is not fit")
	case len(facts.Uses) > MaxSurfaces:
		return invalid("the facts hold too many entries")
	}
	built := facts.Built
	if err := validateBuilt(Built{Runtime: built.Runtime, Kit: built.Kit, VitePreset: built.VitePreset}); err != nil {
		return err
	}
	paths := make([]string, len(facts.Files))
	for i, file := range facts.Files {
		if !validAssetPath(file.Path) || !validHexDigest(file.SHA256) {
			return invalid("a file is not a path under assets/ and a sha256 digest")
		}
		paths[i] = file.Path
	}
	slices.Sort(paths)
	if len(slices.Compact(paths)) != len(facts.Files) {
		return invalid("a file is listed twice")
	}
	return validateUses(facts.Uses)
}

// validAssetPath is a slash-separated path under assets/ with no element that leads elsewhere and no character that
// could hide text where it is shown.
func validAssetPath(path string) bool {
	return len(path) <= maxPathBytes && utf8.ValidString(path) && strings.HasPrefix(path, uiAssetsPrefix) &&
		fs.ValidPath(path) && !strings.ContainsFunc(path, func(r rune) bool { return r == '\\' || !visibleRune(r) })
}

// visibleRune is a printable character that shows as something: not the replacement character, a filler or other
// default-ignorable code point, a variation selector or the blank braille pattern.
func visibleRune(r rune) bool {
	return unicode.IsPrint(r) && r != utf8.RuneError && r != '\u2800' &&
		!unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r) && !unicode.Is(unicode.Variation_Selector, r)
}
