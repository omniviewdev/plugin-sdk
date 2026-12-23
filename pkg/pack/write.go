package pack

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

const (
	manifestName = "plugin.yaml"
	fileMode     = 0o644
	binaryMode   = 0o755
)

// Member is one file of an archive: bytes in memory, or a file on disk with the size and digest it is to have.
type Member struct {
	Name string

	mode int64
	data []byte
	// tree and path name a file that is read as it is written; empty for a member held in data.
	tree   string
	path   string
	size   int64
	digest string
	// folder is an entry of a folder, which only an archive that is read holds.
	folder bool
}

// NewMember is a member of bytes, mode 0644, for what a caller adds to the members of Collect.
func NewMember(name string, data []byte) Member {
	return Member{Name: name, mode: fileMode, data: data, size: int64(len(data))}
}

// Write writes the members to a new file at dst: the manifest first, then contract.json, then the rest by name. It
// refuses a name that is not portable, and two names that are equal under case folding. It writes a temporary file
// beside dst and gives it the name only when it is whole, and never replaces a file. The same members give the same
// bytes from the same Go version: compress/gzip may encode them otherwise in another.
func Write(dst string, members []Member) (err error) {
	members = slices.Clone(members)
	if err = checkNames(members); err != nil {
		return err
	}
	slices.SortFunc(members, func(a, b Member) int {
		return cmp.Or(cmp.Compare(rank(a.Name), rank(b.Name)), strings.Compare(a.Name, b.Name))
	})
	temp, err := os.CreateTemp(filepath.Dir(dst), ".pack-*")
	if err != nil {
		return err
	}
	// published is whether dst is this call's: a write that fails leaves none of it, so that it can be tried again.
	published := false
	defer func() {
		if remove := os.Remove(temp.Name()); remove != nil && !errors.Is(remove, fs.ErrNotExist) {
			err = errors.Join(err, remove)
		}
		if err != nil && published {
			err = errors.Join(err, os.Remove(dst))
		}
	}()
	if err = errors.Join(writeArchive(temp, members), temp.Chmod(fileMode), temp.Close()); err != nil {
		return err
	}
	// A link, unlike a rename, fails when the name is taken.
	if err = hardLink(temp.Name(), dst); err == nil {
		published = true
		return nil
	}
	if errors.Is(err, fs.ErrExist) {
		return err
	}
	return renameNew(temp.Name(), dst, &published)
}

// renameNew gives the whole file at src the name dst on a disk with no hard links. A rename would replace a file, so
// it looks first, under a lock file that only one writer can make; the name never holds part of a file.
func renameNew(src, dst string, published *bool) (err error) {
	lock := dst + ".lock"
	held, err := os.OpenFile(lock, os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("pack: another pack holds the lock %q; remove it if none is running", lock)
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, held.Close(), os.Remove(lock)) }()
	switch _, err = os.Lstat(dst); {
	case err == nil:
		return &fs.PathError{Op: "pack", Path: dst, Err: fs.ErrExist}
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	err = os.Rename(src, dst)
	*published = err == nil
	return err
}

//nolint:gochecknoglobals // Replaced by a test.
var hardLink = os.Link

func rank(name string) int {
	order := [...]string{manifestName, contract.FactsFile}
	if i := slices.Index(order[:], name); i >= 0 {
		return i
	}
	return len(order)
}

// checkNames is what the writer asks of the names of an archive: that every disk holds each one, and checkLayout.
func checkNames(members []Member) error {
	for _, member := range members {
		if !portable(member.Name) {
			return fmt.Errorf("pack: %q is not a portable path inside the archive", member.Name)
		}
	}
	return checkLayout(members)
}

// foldedName is a member's name and the same name with no case.
type foldedName struct {
	name, lower string
	folder      bool
}

// checkLayout refuses a name that is not a plain relative path, one in data/ or store/, which a host keeps for itself,
// and names that are equal under case folding, a folder of one name included. It holds nothing for each folder of a
// name: in the order of compareNames the names of one folder are neighbors.
func checkLayout(members []Member) error {
	names := make([]foldedName, len(members))
	for i, member := range members {
		name := member.Name
		if !fs.ValidPath(name) || name == "." {
			return fmt.Errorf("pack: %q is not a path inside the archive", name)
		}
		if reserved(name) {
			return fmt.Errorf("pack: %q is in a folder that the host keeps for itself", name)
		}
		names[i] = foldedName{name: name, lower: strings.ToLower(name), folder: member.folder}
	}
	slices.SortFunc(names, func(a, b foldedName) int { return compareNames(a.lower, b.lower) })
	for i := 1; i < len(names); i++ {
		if err := checkNeighbors(names[i-1], names[i]); err != nil {
			return err
		}
	}
	return nil
}

// compareNames orders names with the separator before every other byte, so that what is in a folder follows it.
func compareNames(a, b string) int {
	for i := range min(len(a), len(b)) {
		switch {
		case a[i] == b[i]:
			continue
		case a[i] == '/':
			return -1
		case b[i] == '/':
			return 1
		}
		return cmp.Compare(a[i], b[i])
	}
	return cmp.Compare(len(a), len(b))
}

// checkNeighbors walks the folders that two names share. Folding never makes or takes a separator, so each name and
// its folded form have the same parts, however many bytes a letter folds to.
func checkNeighbors(a, b foldedName) error {
	refused := func() error {
		return fmt.Errorf("pack: %q and %q are one name where case does not count", a.name, b.name)
	}
	aName, aLower, bName, bLower := a.name, a.lower, b.name, b.lower
	for {
		aPart, aRest, aMore := strings.Cut(aLower, "/")
		bPart, bRest, bMore := strings.Cut(bLower, "/")
		if aPart != bPart {
			return nil
		}
		aSpelled, aNext, _ := strings.Cut(aName, "/")
		bSpelled, bNext, _ := strings.Cut(bName, "/")
		switch {
		case aSpelled != bSpelled, !aMore && !a.folder, !bMore && !b.folder, !aMore && !bMore:
			return refused()
		case !aMore || !bMore:
			return nil
		}
		aName, aLower, bName, bLower = aNext, aRest, bNext, bRest
	}
}

// portable reports whether every part of a slash-separated name is one that any disk holds as it is spelled: printable
// ASCII that Windows holds too.
func portable(name string) bool {
	return !strings.ContainsFunc(name, func(r rune) bool { return r > '~' }) && windowsHolds(name)
}

// windowsHolds reports whether Windows can write the name: none of the characters that it refuses, no trailing dot or
// space, and no name of a device.
func windowsHolds(name string) bool {
	for part := range strings.SplitSeq(name, "/") {
		if strings.TrimRight(part, ". ") != part || strings.ContainsFunc(part, func(r rune) bool {
			return r < ' ' || strings.ContainsRune(`\:?*<>|"`, r)
		}) {
			return false
		}
		stem, _, _ := strings.Cut(part, ".")
		// A device name has three or four letters: a stem of another length is not folded to find one.
		if stem = strings.TrimRight(stem, " "); (len(stem) == 3 || len(stem) == 4) && windowsDevice(strings.ToUpper(stem)) {
			return false
		}
	}
	return true
}

func windowsDevice(stem string) bool {
	switch stem {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	number, found := strings.CutPrefix(stem, "COM")
	if !found {
		number, found = strings.CutPrefix(stem, "LPT")
	}
	return found && len(number) == 1 && number >= "1" && number <= "9"
}

// checkDataOnly refuses what a host takes for an executable in a plugin that runs nothing.
func checkDataOnly(members []Member) error {
	for _, member := range members {
		name := strings.ToLower(member.Name)
		base := path.Base(name)
		if name == "bin" || name == "backend/bin" || strings.HasPrefix(name, "bin/") ||
			strings.HasPrefix(name, "backend/bin/") ||
			!member.folder && (base == "plugin" || base == "plugin.exe" || member.mode&^dataModes != 0) {
			return fmt.Errorf("pack: a plugin of data only cannot hold %q", member.Name)
		}
	}
	return nil
}

func reserved(name string) bool {
	first, _, _ := strings.Cut(name, "/")
	return strings.EqualFold(first, "data") || strings.EqualFold(first, "store")
}

func writeArchive(out io.Writer, members []Member) error {
	compressed := gzip.NewWriter(out)
	archive := tar.NewWriter(compressed)
	for _, member := range members {
		header := &tar.Header{
			Typeflag: tar.TypeReg, Name: member.Name, Size: member.size, Mode: member.mode,
			ModTime: time.Unix(0, 0), Format: tar.FormatUSTAR,
		}
		if err := archive.WriteHeader(header); err != nil {
			return fmt.Errorf("pack: %q: %w", member.Name, err)
		}
		if err := member.copyTo(archive); err != nil {
			return fmt.Errorf("pack: %q: %w", member.Name, err)
		}
	}
	return errors.Join(archive.Close(), compressed.Close())
}

var errChanged = errors.New("the file changed after it was listed")

func (m Member) copyTo(out io.Writer) (err error) {
	if m.tree == "" {
		_, err = io.Copy(out, bytes.NewReader(m.data))
		return err
	}
	file, size, closeFile, err := openRegular(m.tree, m.path)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, closeFile()) }()
	if size != m.size {
		return errChanged
	}
	sum := sha256.New()
	if _, err = io.CopyN(io.MultiWriter(out, sum), file, m.size); err != nil {
		if errors.Is(err, io.EOF) {
			return errChanged
		}
		return err
	}
	if hex.EncodeToString(sum.Sum(nil)) != m.digest {
		return errChanged
	}
	return nil
}
