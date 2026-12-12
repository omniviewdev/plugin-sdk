package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/theme"
)

const (
	manifestName   = "plugin.yaml"
	publicFileMode = 0o644
	publicDirMode  = 0o755
)

type source struct {
	owner    string
	families []SourceFamily
	findings []LintFinding
	archive  []archiveMember
}

func singleFamilySource(owner, file string, data []byte) source {
	return source{
		owner: owner, families: []SourceFamily{{File: file, Family: data}},
		findings: nil, archive: nil,
	}
}

type pluginManifest struct {
	ID           string            `yaml:"id"`
	Version      string            `yaml:"version"`
	Name         string            `yaml:"name,omitempty"`
	Description  string            `yaml:"description,omitempty"`
	Category     string            `yaml:"category,omitempty"`
	Capabilities []string          `yaml:"capabilities"`
	Themes       *theme.ThemesSpec `yaml:"themes,omitempty"`
}

func schemaFinding(file string, err error) LintFinding {
	return LintFinding{File: file, Variant: "", Role: "", Rule: "schema", Severity: severityError, Message: err.Error()}
}

func (input *source) addError(file string, err error) {
	input.findings = append(input.findings, schemaFinding(file, err))
}

func readSource(path string, packing bool) source {
	var input source
	info, err := os.Lstat(path)
	switch {
	case err != nil:
	case info.IsDir():
		return readBundle(path, info, packing)
	case packing:
		err = errors.New("select a theme plugin directory")
	case !info.Mode().IsRegular():
		err = errors.New("select a plugin directory or a regular family file")
	default:
		var family []byte
		family, err = readFamilyFile(path, info)
		if err == nil {
			return singleFamilySource("theme-lint", path, family)
		}
	}
	input.addError(path, err)
	return input
}

func readFamilyFile(path string, info os.FileInfo) ([]byte, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readStatedFile(root, filepath.Base(path), info, theme.MaxFileSize)
}

func readBundle(path string, info os.FileInfo, packing bool) source {
	var input source
	root, err := os.OpenRoot(path)
	if err != nil {
		input.addError(path, err)
		return input
	}
	defer root.Close()
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		input.addError(path, errors.New("plugin directory changed while opening"))
		return input
	}
	manifestPath := filepath.Join(path, manifestName)
	manifest, err := readBundleMember(root, manifestName, theme.MaxFileSize)
	if err != nil {
		input.addError(manifestPath, err)
		return input
	}
	owner, families, err := readManifest(manifest)
	if err != nil {
		input.addError(manifestPath, err)
		return input
	}
	input.owner = owner
	themesPath := filepath.Join(path, "themes")
	themes, err := openSubdirectory(root, "themes")
	if err != nil {
		input.addError(themesPath, err)
		return input
	}
	defer themes.Close()
	if packing {
		input.archive = append(input.archive, archiveMember{name: manifestName, data: manifest})
	}
	input.readArchiveText(root, path, packing)
	for _, name := range families {
		location := filepath.Join(path, filepath.FromSlash(name))
		data, readErr := readBundleMember(themes, strings.TrimPrefix(name, "themes/"), theme.MaxFileSize)
		if readErr != nil {
			input.addError(location, readErr)
			continue
		}
		input.families = append(input.families, SourceFamily{File: location, Family: data})
		if packing {
			input.archive = append(input.archive, archiveMember{name: name, data: data})
		}
	}
	return input
}

func (input *source) readArchiveText(root *os.Root, path string, packing bool) {
	for _, name := range []string{"README.md", "LICENSE"} {
		data, err := readBundleMember(root, name, theme.MaxFileSize)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			input.addError(filepath.Join(path, name), err)
		default:
			if textErr := theme.ValidateArchiveText(data); textErr != nil {
				input.addError(filepath.Join(path, name), textErr)
				continue
			}
			if packing {
				input.archive = append(input.archive, archiveMember{name: name, data: data})
			}
		}
	}
}

func readManifest(data []byte) (string, []string, error) {
	var manifest config.PluginMeta
	if err := manifest.Load(bytes.NewReader(data)); err != nil {
		return "", nil, err
	}
	if manifest.ID == "" || strings.TrimSpace(manifest.ID) != manifest.ID {
		return "", nil, errors.New("plugin manifest must name its ID")
	}
	if manifest.Themes == nil {
		return "", nil, errors.New("plugin manifest does not declare theme families")
	}
	if err := validatePackManifest(&manifest); err != nil {
		return "", nil, err
	}
	return manifest.ID, manifest.Themes.Families, nil
}

func validatePackManifest(manifest *config.PluginMeta) error {
	if len(manifest.Capabilities) != 1 || manifest.Visuals != nil {
		return errors.New("theme plugin directory must declare only the themes capability; lint a family file directly for a mixed plugin")
	}
	if err := manifest.Validate(); err != nil {
		return err
	}
	if strings.TrimSpace(manifest.Version) == "" {
		return errors.New("theme pack requires a plugin version")
	}
	if !portableFileName(manifest.ID) {
		return fmt.Errorf("plugin ID %q is not a portable file name", manifest.ID)
	}
	for _, name := range manifest.Themes.Families {
		if !portableFileName(strings.TrimPrefix(name, "themes/")) {
			return fmt.Errorf("theme family path %q is not portable", name)
		}
	}
	return nil
}

// Check the output name on every OS. Theme archives can be extracted on Windows.
func portableFileName(name string) bool {
	if !filepath.IsLocal(name) || strings.ContainsAny(name, `/\:*?"<>|`) ||
		strings.HasSuffix(name, ".") || strings.HasSuffix(name, " ") ||
		strings.IndexFunc(name, func(r rune) bool { return r < ' ' }) >= 0 {
		return false
	}
	base, _, _ := strings.Cut(name, ".")
	base = strings.ToLower(strings.TrimRight(base, " "))
	switch base {
	case "con", "prn", "aux", "nul", "conin$", "conout$":
		return false
	}
	if strings.HasPrefix(base, "com") || strings.HasPrefix(base, "lpt") {
		switch base[3:] {
		case "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
			return false
		}
	}
	return true
}

func openSubdirectory(root *os.Root, name string) (*os.Root, error) {
	stated, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !stated.IsDir() {
		return nil, fmt.Errorf("%s must be a directory, not a link", name)
	}
	dir, err := root.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := dir.Stat(".")
	if err != nil || !os.SameFile(stated, opened) {
		dir.Close()
		return nil, fmt.Errorf("%s changed while opening", name)
	}
	return dir, nil
}

func readBundleMember(root *os.Root, name string, limit int64) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	return readStatedFile(root, name, info, limit)
}

func readStatedFile(root *os.Root, name string, info os.FileInfo, limit int64) ([]byte, error) {
	if !info.Mode().IsRegular() || info.Size() > limit {
		return nil, fmt.Errorf("%s must be a regular file no larger than %d bytes", name, limit)
	}
	// A file replaced with a FIFO must not block before the identity check.
	file, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) || !opened.Mode().IsRegular() || opened.Size() > limit {
		return nil, fmt.Errorf("%s changed while opening", name)
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err == nil && int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", name, limit)
	}
	return data, err
}
