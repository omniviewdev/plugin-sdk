package pack

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// The bounds of what one pack reads into memory.
const (
	maxManifestBytes = 256 << 10
	maxDataBytes     = 64 << 20
)

// Source is what a pack is made from.
type Source struct {
	// Dir is the root of the plugin's source, which holds plugin.yaml.
	Dir string
	// Version and ID, when set, are written into the packed manifest.
	Version string
	ID      string
	// Binary is the path of the built binary of a plugin with a backend; Windows names it bin/plugin.exe.
	Binary  string
	Windows bool
	// UIDir is the folder of the built UI and UIFiles the files under its assets/, as the build listed them.
	UIDir   string
	UIFiles []contract.UIFile
}

// Package is what an archive of a source holds, and the manifest as it is packed.
type Package struct {
	Manifest config.PluginMeta
	Members  []Member
}

// InvalidError is a source that a validator refused: its findings are K009 for the manifest and K010 for a data file.
type InvalidError struct {
	Findings []contract.Finding
}

// Error implements error with the first finding.
func (e *InvalidError) Error() string {
	text := "pack: " + e.Findings[0].Message
	if more := len(e.Findings) - 1; more > 0 {
		text += fmt.Sprintf(" (and %d more)", more)
	}
	return text
}

func invalidData(file string, problem any) error {
	return &InvalidError{Findings: []contract.Finding{contract.DataFileInvalid(file, problem)}}
}

// collector gathers the members of one source.
type collector struct {
	src     Source
	members []Member
	held    map[string]int
	read    int
	// sourceID is the id that the source's manifest holds, before a stamp.
	sourceID string
}

// Collect reads and validates a source and lists what its archive holds. It runs nothing. A data file that its
// validator refuses, or that is declared and not there, is an *InvalidError, and so is a manifest that does not load.
func Collect(src Source) (Package, error) {
	c := &collector{src: src, held: map[string]int{}}
	meta, err := c.manifest()
	if err != nil {
		return Package{}, err
	}
	for _, step := range []func(*config.PluginMeta) error{
		c.themes, c.checks, c.visuals, c.agent, c.icon, c.documents, c.ui, c.binary,
	} {
		if err = step(&meta); err != nil {
			return Package{}, err
		}
	}
	if err = checkNames(c.members); err != nil {
		return Package{}, err
	}
	return Package{Manifest: meta, Members: c.members}, nil
}

// add holds data as the member name; a second add of a name replaces the first.
func (c *collector) add(name string, data []byte) {
	member := NewMember(name, data)
	if i, ok := c.held[name]; ok {
		c.members[i] = member
		return
	}
	c.held[name] = len(c.members)
	c.members = append(c.members, member)
}

// file reads the file of the source at name, of at most limit bytes, within what one pack may hold.
func (c *collector) file(name string, limit int) ([]byte, error) {
	data, err := readFile(c.src.Dir, name, min(limit, maxDataBytes-c.read))
	c.read += len(data)
	return data, err
}

// declared reads a file that the manifest names; one that is not there is K010.
func (c *collector) declared(name string, limit int) ([]byte, error) {
	data, err := c.file(name, limit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, invalidData(name, nil)
	}
	return data, err
}

var errIrregular = errors.New("a link or a file that is not regular is not packed")

// openRegular opens the file at the slash-separated name inside dir, through an os.Root, and refuses a name that is not
// a plain relative path, a link at any step of it and anything but a regular file.
func openRegular(dir, name string) (io.Reader, int64, func() error, error) {
	if !fs.ValidPath(name) || name == "." {
		return nil, 0, nil, fmt.Errorf("pack: %q is not a path inside the source", name)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, 0, nil, err
	}
	fail := func(err error) (io.Reader, int64, func() error, error) {
		return nil, 0, nil, fmt.Errorf("pack: %q: %w", name, errors.Join(err, root.Close()))
	}
	var listed fs.FileInfo
	for i := 0; i <= len(name); i++ {
		if i < len(name) && name[i] != '/' {
			continue
		}
		if listed, err = root.Lstat(filepath.FromSlash(name[:i])); err != nil {
			return fail(err)
		}
		if listed.Mode()&fs.ModeSymlink != 0 || i < len(name) && !listed.IsDir() {
			return fail(errIrregular)
		}
	}
	if !listed.Mode().IsRegular() {
		return fail(errIrregular)
	}
	file, err := root.OpenFile(filepath.FromSlash(name), os.O_RDONLY|openFlags, 0)
	if err != nil {
		return fail(err)
	}
	opened, err := file.Stat()
	if err != nil || !os.SameFile(listed, opened) {
		return fail(errors.Join(err, errChanged, file.Close()))
	}
	return file, opened.Size(), func() error { return errors.Join(file.Close(), root.Close()) }, nil
}

// readFile reads the regular file at name inside dir, of at most limit bytes.
func readFile(dir, name string, limit int) ([]byte, error) {
	file, size, closeFile, err := openRegular(dir, name)
	if err != nil {
		return nil, err
	}
	var out bytes.Buffer
	if size <= int64(limit) {
		out.Grow(int(size) + 1)
		_, err = out.ReadFrom(io.LimitReader(file, int64(limit)+1))
	}
	if err = errors.Join(err, closeFile()); err != nil {
		return nil, err
	}
	if size > int64(limit) || out.Len() > limit {
		return nil, fmt.Errorf("pack: %q is larger than %d bytes", name, limit)
	}
	return out.Bytes(), nil
}

// present reads a file that an archive holds when the source has it.
func (c *collector) present(name string, limit int) ([]byte, bool, error) {
	data, err := c.file(name, limit)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	return data, err == nil, err
}

// documents adds the README and licence files of the root, and the licence files beside the data members. A theme
// bundle holds only the two of the root that a host allows, as text it accepts.
func (c *collector) documents(meta *config.PluginMeta) error {
	bundle := meta.IsThemeBundle()
	names := []string{"README.md", "LICENSE"}
	if !bundle {
		names = append(names, "NOTICE")
		seen := map[string]bool{".": true}
		for _, member := range c.members {
			for dir := path.Dir(member.Name); !seen[dir]; dir = path.Dir(dir) {
				seen[dir] = true
				names = append(names, path.Join(dir, "LICENSE"), path.Join(dir, "NOTICE"))
			}
		}
	}
	for _, name := range names {
		if _, held := c.held[name]; held {
			continue
		}
		data, ok, err := c.present(name, maxDataBytes)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if bundle {
			if err = validateText(name, data); err != nil {
				return err
			}
		}
		c.add(name, data)
	}
	return nil
}

// icon adds the file that icon_url names, when it is a path and not an address.
func (c *collector) icon(meta *config.PluginMeta) error {
	name := strings.TrimPrefix(meta.IconURL, "./")
	if name == "" || strings.Contains(name, "://") || strings.HasPrefix(name, "data:") {
		return nil
	}
	data, err := c.declared(name, maxDataBytes)
	if err != nil {
		return err
	}
	c.add(name, data)
	return nil
}

// ui lists the files that the UI build listed; they are read as they are written.
func (c *collector) ui(*config.PluginMeta) error {
	for _, file := range c.src.UIFiles {
		if !strings.HasPrefix(file.Path, "assets/") {
			return fmt.Errorf("pack: %q is not under assets/", file.Path)
		}
		_, size, closeFile, err := openRegular(c.src.UIDir, file.Path)
		if err != nil {
			return err
		}
		if err = closeFile(); err != nil {
			return err
		}
		c.members = append(c.members, Member{
			Name: file.Path, mode: fileMode, tree: c.src.UIDir, path: file.Path, size: size, digest: file.SHA256,
		})
	}
	return nil
}

// binary adds the binary of a plugin with a backend, with the digest it has now.
func (c *collector) binary(meta *config.PluginMeta) (err error) {
	switch {
	case !meta.HasBackendCapabilities() && c.src.Binary == "":
		return nil
	case !meta.HasBackendCapabilities():
		return errors.New("pack: a binary was given and the manifest declares no backend capability")
	case c.src.Binary == "":
		return errors.New("pack: the manifest declares a backend capability and no binary was given")
	}
	dir, base := filepath.Split(c.src.Binary)
	if dir == "" {
		dir = "."
	}
	file, size, closeFile, err := openRegular(dir, base)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeFile()) }()
	sum := sha256.New()
	if _, err = io.Copy(sum, file); err != nil {
		return err
	}
	name := "bin/plugin"
	if c.src.Windows {
		name += ".exe"
	}
	c.members = append(c.members, Member{
		Name: name, mode: binaryMode, tree: dir, path: base, size: size, digest: hex.EncodeToString(sum.Sum(nil)),
	})
	return nil
}
