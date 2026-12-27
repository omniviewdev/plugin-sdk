package pack

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/config"
	"github.com/omniviewdev/plugin-sdk/pkg/contract"
	"github.com/omniviewdev/plugin-sdk/pkg/theme"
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
	// SourceMaps packs source maps, which are refused otherwise.
	SourceMaps bool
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

// broken is a rule of the archive that a file breaks, in a sentence of the packer's own, which holds nothing that the
// file chose and so is quoted by K010 (see contract.DataFileInvalid).
type broken string

// ValueFreeProblem gives the sentence: a broken rule is about the whole file.
func (b broken) ValueFreeProblem() (string, int, string) { return "", 0, string(b) }

const (
	brokenMissing     broken = "the manifest names this file, and it is not there or is over its size limit."
	brokenSize        broken = "the file is over its size limit."
	brokenUndeclared  broken = "the manifest declares no such file, or it is one that may run."
	brokenFamily      broken = "the file is not a theme family that a host loads."
	brokenFamilyTwice broken = "another theme family of the manifest has the same id."
	brokenVisuals     broken = "the file is not part of a visual pack that a host loads."
	brokenIconPath    broken = "icon_url is not the path of an svg, png, webp or jpeg image in the archive."
	brokenIconContent broken = "the content of the icon is not of the kind that its name says."
	brokenIconEmpty   broken = "the icon is an SVG with nothing drawn in it, which a host would show as an empty box."
	brokenText        broken = "the text is not one that a host shows."
)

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
	// source, when set, gives the files in place of the folder src.Dir: those of an archive.
	source func(name string, limit int) ([]byte, error)
}

// CheckData reads and validates what of a source needs no build: the manifest and the data files that it names, by the
// rules of an archive. A file that is refused is an *InvalidError, as Collect has it.
func CheckData(dir string) error {
	c := &collector{src: Source{Dir: dir}, held: map[string]int{}}
	meta, err := c.manifest()
	if err != nil {
		return err
	}
	// An icon under assets/ may be one that the UI build writes: without the list of the build, only Collect can say
	// that it is missing.
	icon := func(meta *config.PluginMeta) error {
		built := path.Clean(strings.TrimSpace(meta.IconURL))
		if meta.HasUICapabilities() && strings.HasPrefix(built, "assets/") && fs.ValidPath(built) {
			if _, statErr := os.Lstat(filepath.Join(dir, filepath.FromSlash(built))); errors.Is(statErr, fs.ErrNotExist) {
				return nil
			}
		}
		return c.icon(meta)
	}
	for _, step := range []func(*config.PluginMeta) error{c.themes, c.checks, c.visuals, c.agent, icon, c.documents} {
		if err = step(&meta); err != nil {
			return err
		}
	}
	if err = checkNames(c.members); err != nil || !meta.IsDataOnly() {
		return err
	}
	return checkDataOnly(c.members)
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
	if meta.IsDataOnly() {
		if err = checkDataOnly(c.members); err != nil {
			return Package{}, err
		}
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

// file reads the file of the source at name, of at most limit bytes, within what one pack may hold. A file that is
// already held is given as it is held: what is written is what was checked.
func (c *collector) file(name string, limit int) ([]byte, error) {
	if i, held := c.held[name]; held {
		if len(c.members[i].data) > limit {
			return nil, fmt.Errorf("pack: %q: %w", name, errTooLarge)
		}
		return c.members[i].data, nil
	}
	read := c.source
	if read == nil {
		read = func(name string, limit int) ([]byte, error) { return readFile(c.src.Dir, name, limit) }
	}
	data, err := read(name, min(limit, maxDataBytes-c.read))
	c.read += len(data)
	return data, err
}

// declared reads a file that the manifest names; one that is not there or is too large is K010.
func (c *collector) declared(name string, limit int) ([]byte, error) {
	data, err := c.file(name, limit)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errTooLarge) {
		return nil, invalidData(name, brokenMissing)
	}
	return data, err
}

var (
	errIrregular = errors.New("a link or a file that is not regular is not packed")
	errTooLarge  = errors.New("the file is larger than its bound")
)

// spelled reports whether the folder of root that holds name lists it with these letters: a disk that does not tell
// case apart opens a file by another spelling, which another disk and a host would not.
func spelled(root *os.Root, name string) error {
	entries, err := fs.ReadDir(root.FS(), path.Dir(name))
	if err != nil {
		return err
	}
	base := path.Base(name)
	for _, entry := range entries {
		if entry.Name() == base {
			return nil
		}
	}
	return fs.ErrNotExist
}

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
		if err = spelled(root, name[:i]); err != nil {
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
		return nil, fmt.Errorf("pack: %q is larger than %d bytes: %w", name, limit, errTooLarge)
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
// bundle holds only the two of the root that a host allows, as text it accepts and within the size it reads.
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
		limit := maxDataBytes
		if bundle {
			limit = theme.MaxFileSize
		}
		data, ok, err := c.present(name, limit)
		if bundle && errors.Is(err, errTooLarge) {
			return invalidData(name, brokenSize)
		}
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

// maxIconBytes is the most bytes of an icon that a host serves.
const maxIconBytes = 256 << 10

// icon adds the file that icon_url names, when it is a path and not an address. It must be one that a host serves: an
// svg, png, webp or jpeg image of at most maxIconBytes. A theme bundle holds none.
func (c *collector) icon(meta *config.PluginMeta) error {
	declared := strings.TrimSpace(meta.IconURL)
	if declared == "" || strings.Contains(declared, "://") || strings.HasPrefix(declared, "data:") {
		return nil
	}
	name := path.Clean(declared)
	// A theme bundle holds no file of its own for an icon; one of its declared visual files is held already.
	_, held := c.held[name]
	if strings.ContainsAny(declared, "\\:?#\x00") || !fs.ValidPath(name) || name == "." || iconMatches(name) == nil ||
		meta.IsThemeBundle() && !held {
		return invalidData(manifestName, brokenIconPath)
	}
	data, err := c.iconBytes(name)
	if err != nil {
		return err
	}
	if !iconMatches(name)(data) {
		return invalidData(name, brokenIconContent)
	}
	if strings.EqualFold(path.Ext(name), ".svg") && !svgDraws(data) {
		return invalidData(name, brokenIconEmpty)
	}
	c.add(name, data)
	return nil
}

// iconBytes reads the icon: the file that the UI build listed under that name, else the file of the source.
func (c *collector) iconBytes(name string) ([]byte, error) {
	i := slices.IndexFunc(c.src.UIFiles, func(file contract.UIFile) bool { return file.Path == name })
	if i < 0 {
		return c.declared(name, maxIconBytes)
	}
	data, err := readFile(c.src.UIDir, name, maxIconBytes)
	if errors.Is(err, errTooLarge) {
		return nil, invalidData(name, brokenSize)
	}
	if err != nil {
		return nil, err
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != c.src.UIFiles[i].SHA256 {
		return nil, fmt.Errorf("pack: %q: %w", name, errChanged)
	}
	return data, nil
}

// iconMatches is the test of the bytes of an icon of that name, or nil for a name that a host serves no icon by.
func iconMatches(name string) func([]byte) bool {
	prefix := func(magic string) func([]byte) bool {
		return func(data []byte) bool { return bytes.HasPrefix(data, []byte(magic)) }
	}
	switch strings.ToLower(path.Ext(name)) {
	case ".svg":
		return svgDocument
	case ".png":
		return prefix("\x89PNG\r\n\x1a\n")
	case ".jpg", ".jpeg":
		return prefix("\xFF\xD8\xFF")
	case ".webp":
		return func(data []byte) bool {
			return len(data) >= webpHeader && string(data[:4]) == "RIFF" && string(data[8:webpHeader]) == "WEBP"
		}
	}
	return nil
}

// webpHeader is the bytes that say a file is WebP: "RIFF", the size and "WEBP".
const webpHeader = 12

// svgDocument is a host's rule of an SVG icon: after an optional byte order mark, XML declaration, comments and a
// doctype with no internal subset, the svg element.
func svgDocument(data []byte) bool {
	rest := bytes.TrimPrefix(data, []byte("\xEF\xBB\xBF"))
	for {
		rest = bytes.TrimLeft(rest, " \t\r\n")
		var end string
		switch {
		case bytes.HasPrefix(rest, []byte("<?")):
			end = "?>"
		case bytes.HasPrefix(rest, []byte("<!--")):
			end = "-->"
		case bytes.HasPrefix(rest, []byte("<!DOCTYPE")):
			closing := bytes.IndexByte(rest, '>')
			if closing < 0 || bytes.IndexByte(rest[:closing], '[') >= 0 {
				return false
			}
			rest = rest[closing+1:]
			continue
		default:
			after, found := bytes.CutPrefix(rest, []byte("<svg"))
			return found && len(after) > 0 && strings.IndexByte(" \t\r\n>/", after[0]) >= 0
		}
		at := bytes.Index(rest, []byte(end))
		if at < 0 {
			return false
		}
		rest = rest[at+len(end):]
	}
}

// svgDraws says whether an SVG has an element that puts something on the screen: a shape, a path with an outline, text,
// an image or a use of one. What stands in a definition is drawn only where another element refers to it.
func svgDraws(data []byte) bool {
	decoder := xml.NewDecoder(bytes.NewReader(data))
	decoder.Strict = false
	decoder.Entity = xml.HTMLEntity
	// Element and attribute names are ASCII in every encoding an SVG is written in: the text is not converted.
	decoder.CharsetReader = func(_ string, input io.Reader) (io.Reader, error) { return input, nil }
	aside := 0
	for {
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		switch element := token.(type) {
		case xml.StartElement:
			switch element.Name.Local {
			case "defs", "symbol", "clipPath", "mask", "pattern", "marker":
				aside++
				continue
			}
			if aside > 0 {
				aside++
			} else if drawn(element) {
				return true
			}
		case xml.EndElement:
			if aside > 0 {
				aside--
			}
		}
	}
}

// drawn says whether an element of an SVG, where it stands, puts something on the screen.
func drawn(element xml.StartElement) bool {
	switch element.Name.Local {
	case "rect", "circle", "ellipse", "line", "polyline", "polygon", "text", "image", "use", "foreignObject":
		return true
	case "path":
		return slices.ContainsFunc(element.Attr, func(attribute xml.Attr) bool {
			return attribute.Name.Local == "d" && strings.TrimSpace(attribute.Value) != ""
		})
	}
	return false
}

// ui lists the files that the UI build listed; they are read as they are written.
func (c *collector) ui(meta *config.PluginMeta) error {
	switch {
	case meta.HasUICapabilities() && len(c.src.UIFiles) == 0:
		return errors.New("pack: the manifest declares the ui capability and no UI files were given")
	case !meta.HasUICapabilities() && len(c.src.UIFiles) > 0:
		return errors.New("pack: UI files were given and the manifest declares no ui capability")
	}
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
		if !c.src.SourceMaps {
			if err = refuseSourceMap(c.src.UIDir, file.Path); err != nil {
				return err
			}
		}
		member := Member{
			Name: file.Path, mode: fileMode, tree: c.src.UIDir, path: file.Path, size: size, digest: file.SHA256,
		}
		// A name that is already held, such as the icon's, is the listed file or two files claim it: what is written is
		// checked against the list either way.
		i, held := c.held[file.Path]
		if !held {
			c.members = append(c.members, member)
			continue
		}
		if sum := sha256.Sum256(c.members[i].data); hex.EncodeToString(sum[:]) != file.SHA256 {
			return fmt.Errorf("pack: %q is a file of the source and another of the UI build", file.Path)
		}
		c.members[i] = member
	}
	return nil
}

// inlineMap is the comment that carries a source map inside the file it maps, wherever it stands: a minifier leaves it
// at the end of its one line. Code that only names the comment has no data after it.
var inlineMap = regexp.MustCompile(`[/*][#@]\s+sourceMappingURL=(?i:data):[^\s,'"]*,[A-Za-z0-9+/%]`)

// refuseSourceMap fails for a listed file that is a source map or carries one: anyone downloads an archive, and a map
// holds the source it was built from.
func refuseSourceMap(dir, name string) error {
	switch strings.ToLower(path.Ext(name)) {
	case ".map":
	case ".js", ".mjs", ".cjs", ".css":
		file, _, closeFile, err := openRegular(dir, name)
		if err != nil {
			return err
		}
		found := inlineMap.MatchReader(bufio.NewReader(file))
		if err = closeFile(); err != nil || !found {
			return err
		}
	default:
		return nil
	}
	return fmt.Errorf("pack: %q holds a source map, which would publish the source: "+
		"build without source maps, or pass --source-maps to pack it", name)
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
