package visuals

import (
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/types/capability"
)

// visualsDir is the folder of a bundle that holds its packs and their artwork.
const visualsDir = "visuals/"

// ReadFunc reads the file of a bundle at name, of at most limit bytes. It keeps
// the read inside the bundle and returns an error for a file over limit. No
// more than limit bytes of what it returns are ever decoded.
type ReadFunc func(name string, limit int) ([]byte, error)

// within reads name and refuses more than limit bytes of it.
func (read ReadFunc) within(name string, limit int) ([]byte, error) {
	data, err := read(name, limit)
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, tooLarge(name, limit)
	}
	return data, nil
}

// MemberLimit returns the maximum bytes for a possible visual pack member of a
// bundle, and 0 for a name that can be none. A caller must separately require
// that a pack declares it.
func MemberLimit(name string) int {
	if !strings.HasPrefix(name, visualsDir) || !validDataPath(name) {
		return 0
	}
	switch path.Ext(name) {
	case ".json":
		return maxPackBytes
	case ".svg", ".png":
		return maxPackAssetBytes
	default:
		return 0
	}
}

func validDataPath(name string) bool {
	return len(name) <= maxPackFilePathBytes && fs.ValidPath(name) && name != "." &&
		!strings.ContainsAny(name, `\:`) && strings.IndexFunc(name, unicode.IsControl) < 0
}

// Report counts accepted packs and their graph hints in manifest order.
// WarningCount includes warnings beyond the bounded sample in Warnings.
type Report struct {
	Packs        int      `json:"packs"`
	Relations    int      `json:"relations"`
	Types        int      `json:"types"`
	Lenses       int      `json:"lenses"`
	WarningCount int      `json:"warningCount"`
	Warnings     []string `json:"warnings"`
}

// maxReportWarnings is the sample of warnings a report holds.
const maxReportWarnings = 64

func (r *Report) record(pack *Pack) {
	if graph := pack.Graph; graph != nil {
		r.Relations += len(graph.Relations)
		r.Types += len(graph.Types)
		r.Lenses += len(graph.Lenses)
	}
	r.WarningCount += len(pack.GraphWarnings)
	for _, warning := range pack.GraphWarnings {
		if len(r.Warnings) == maxReportWarnings {
			break
		}
		r.Warnings = append(r.Warnings, fmt.Sprintf("visuals.packs[%d]: %s", r.Packs, warning))
	}
	r.Packs++
}

// ValidateDeclared checks the visual packs a manifest declares, as a host does
// before it installs the plugin: the capability and the visuals key come
// together, each pack is valid and in the visuals folder, so is its artwork,
// and the packs stay within what one plugin shares. A manifest that declares
// neither is valid. On failure the report covers only the packs accepted before
// it.
//
// It reads the pack files and their assets through read, and nothing else. It
// does not check the manifest itself.
func ValidateDeclared(meta config.PluginMeta, read ReadFunc) (Report, error) {
	report := Report{
		Packs: 0, Relations: 0, Types: 0, Lenses: 0,
		WarningCount: 0, Warnings: []string{},
	}
	err := validateDeclared(meta, read, &report)
	return report, err
}

func validateDeclared(meta config.PluginMeta, read ReadFunc, report *Report) error {
	declared := slices.Contains(meta.Capabilities, string(capability.Visuals))
	if !declared && meta.Visuals == nil {
		return nil
	}
	if !declared || meta.Visuals == nil || len(meta.Visuals.Packs) == 0 || len(meta.Visuals.Packs) > MaxPluginPacks {
		return fmt.Errorf("visuals capability requires a visuals.packs list of 1 to %d files and vice versa",
			MaxPluginPacks)
	}
	files := meta.Visuals.Packs
	paths := make(map[string]bool, len(files))
	ids := make(map[string]bool, len(files))
	var budget GraphBudget
	for _, file := range files {
		if MemberLimit(file) != maxPackBytes {
			return fmt.Errorf("invalid visual pack path %q", echo(file))
		}
		canonical := strings.ToLower(file)
		if paths[canonical] {
			return fmt.Errorf("duplicate visual pack path %q", file)
		}
		paths[canonical] = true
		pack, err := parsePack(meta.ID, file, read, true)
		if err != nil {
			return err
		}
		if err = budget.Add(pack.Graph); err != nil {
			return fmt.Errorf("pack %s: %w", file, err)
		}
		if ids[pack.ID] {
			return fmt.Errorf("%s: duplicate visual pack ID %q", file, pack.ID)
		}
		ids[pack.ID] = true
		report.record(&pack)
	}
	return nil
}
