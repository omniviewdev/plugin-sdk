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
}

// NewMember is a member of bytes, mode 0644, for what a caller adds to the members of Collect.
func NewMember(name string, data []byte) Member {
	return Member{Name: name, mode: fileMode, data: data, size: int64(len(data))}
}

// Write writes the members to a new file at dst: the manifest first, then contract.json, then the rest by name. It
// refuses a name that a host would not extract as it is, and two names that are equal under case folding. It writes a
// temporary file beside dst and gives it the name only when it is whole, and never replaces a file.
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
	defer func() {
		if remove := os.Remove(temp.Name()); remove != nil && !errors.Is(remove, fs.ErrNotExist) {
			err = errors.Join(err, remove)
		}
	}()
	if err = errors.Join(writeArchive(temp, members), temp.Chmod(fileMode), temp.Close()); err != nil {
		return err
	}
	// A link, unlike a rename, fails when the name is taken.
	return os.Link(temp.Name(), dst)
}

func rank(name string) int {
	order := [...]string{manifestName, contract.FactsFile}
	if i := slices.Index(order[:], name); i >= 0 {
		return i
	}
	return len(order)
}

// checkNames refuses a name that is not a plain relative path, one in data/ or store/, which a host keeps for itself,
// and names that are equal under case folding, a folder of one name included.
func checkNames(members []Member) error {
	spelled := map[string]string{}
	files := map[string]bool{}
	for _, member := range members {
		name := member.Name
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:\x00") {
			return fmt.Errorf("pack: %q is not a path inside the archive", name)
		}
		if reserved(name) {
			return fmt.Errorf("pack: %q is in a folder that the host keeps for itself", name)
		}
		for prefix := name; prefix != "."; prefix = path.Dir(prefix) {
			folded := strings.ToLower(prefix)
			earlier, seen := spelled[folded]
			file := prefix == name
			if seen && (earlier != prefix || file || files[folded]) {
				return fmt.Errorf("pack: %q and %q are one name where case does not count", earlier, prefix)
			}
			spelled[folded] = prefix
			files[folded] = files[folded] || file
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
		return errChanged
	}
	if hex.EncodeToString(sum.Sum(nil)) != m.digest {
		return errChanged
	}
	return nil
}
