package pack

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// The bounds of an archive that is read: its bytes, compressed and not, and its entries.
const (
	maxArchiveBytes   = 1 << 30
	maxArchiveEntries = 16384
)

type archiveLimits struct {
	bytes   int64
	entries int
}

// ArchiveError is an archive that Verify refuses to read. Its sentence holds nothing of the archive.
type ArchiveError struct{ reason string }

// Error implements error.
func (e *ArchiveError) Error() string { return "pack: the archive " + e.reason }

func refuseArchive(reason string) error { return &ArchiveError{reason: reason} }

const (
	notWhole = "is not a whole tar.gz"
	tooLarge = "is larger than an archive may be"
)

// spooled is a binary of an archive, written to a file of its own so that its build info can be read.
type spooled struct {
	name, path, digest string
}

// contents is what one pass over an archive keeps: the data members, and the binaries in files.
type contents struct {
	data     map[string][]byte
	binaries []spooled
}

// archiveReader reads one archive. It extracts nothing: a member is held in memory, hashed into the spool folder or
// read past.
type archiveReader struct {
	limits archiveLimits
	spool  string
	found  contents
	// names are those of every file, and declared and held the bytes of their headers and of the data in memory.
	names          []Member
	declared, held int64
}

// readArchive reads the archive at path, writing its binaries to the folder spool.
func readArchive(ctx context.Context, path, spool string, limits archiveLimits) (contents, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|openFlags, 0)
	if err != nil {
		return contents{}, err
	}
	found, err := readOpened(ctx, file, spool, limits)
	return found, errors.Join(err, file.Close())
}

func readOpened(ctx context.Context, file *os.File, spool string, limits archiveLimits) (contents, error) {
	info, err := file.Stat()
	switch {
	case err != nil:
		return contents{}, err
	case !info.Mode().IsRegular():
		return contents{}, refuseArchive("is not a regular file")
	case info.Size() > limits.bytes:
		return contents{}, refuseArchive(tooLarge)
	}
	r := &archiveReader{limits: limits, spool: spool, found: contents{data: map[string][]byte{}, binaries: nil}}
	if err = r.read(ctx, file); err != nil {
		return contents{}, err
	}
	return r.found, nil
}

func (r *archiveReader) read(ctx context.Context, source io.Reader) error {
	compressed, err := gzip.NewReader(source)
	if err != nil {
		return refuseArchive(notWhole)
	}
	// One byte over the bound tells a stream that reaches it from one that ends at it.
	stream := &io.LimitedReader{R: compressed, N: r.limits.bytes + 1}
	err = r.entries(ctx, tar.NewReader(stream))
	if err == nil {
		// The end of the stream holds its checksum: an archive that is cut short fails here.
		_, err = io.Copy(io.Discard, stream)
	}
	var refused *ArchiveError
	var unread *fs.PathError
	switch {
	case errors.As(err, &refused) || errors.As(err, &unread) || ctx.Err() != nil:
		return err
	case stream.N <= 0:
		return refuseArchive(tooLarge)
	case err != nil:
		return refuseArchive(notWhole)
	}
	if checkNames(r.names) != nil {
		return refuseArchive("holds a name that is not fit, or one name twice")
	}
	return nil
}

// entries reads every entry. An error that is not an *ArchiveError or a file's is of a stream that is not an archive.
func (r *archiveReader) entries(ctx context.Context, archive *tar.Reader) error {
	for count := 1; ; count++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := archive.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if count > r.limits.entries {
			return refuseArchive("holds more entries than an archive may")
		}
		if err = r.entry(header, archive); err != nil {
			return err
		}
	}
}

func (r *archiveReader) entry(header *tar.Header, body io.Reader) error {
	name := header.Name
	switch header.Typeflag {
	case tar.TypeDir:
		name = strings.TrimSuffix(name, "/")
	case tar.TypeReg:
	default:
		return refuseArchive("holds an entry that is not a regular file")
	}
	if !fs.ValidPath(name) || name == "." {
		return refuseArchive("holds a path that is not inside it")
	}
	if header.Typeflag == tar.TypeDir {
		return nil
	}
	// A header can claim more bytes than the stream holds, so it is bounded before anything is made of it.
	if header.Size > r.limits.bytes-r.declared {
		return refuseArchive(tooLarge)
	}
	r.declared += header.Size
	r.names = append(r.names, Member{Name: name})
	switch {
	case name == "bin/plugin" || name == "bin/plugin.exe":
		return r.binary(name, body)
	case strings.HasPrefix(name, "assets/"):
		_, err := io.Copy(io.Discard, body)
		return err
	case (name == manifestName || name == contract.FactsFile) && header.Size > maxManifestBytes:
		return refuseArchive("holds a manifest or facts larger than they may be")
	case header.Size > maxDataBytes-r.held:
		return refuseArchive("holds more data than an archive may")
	}
	data, err := io.ReadAll(body)
	r.held += int64(len(data))
	r.found.data[name] = data
	return err
}

func (r *archiveReader) binary(name string, body io.Reader) (err error) {
	// The second entry of one name is refused with the names, after the pass.
	if slices.ContainsFunc(r.found.binaries, func(b spooled) bool { return b.name == name }) {
		return nil
	}
	path := filepath.Join(r.spool, strconv.Itoa(len(r.found.binaries)))
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, ownerOnly)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	sum := sha256.New()
	if _, err = io.Copy(io.MultiWriter(file, sum), body); err != nil {
		return err
	}
	r.found.binaries = append(r.found.binaries,
		spooled{name: name, path: path, digest: hex.EncodeToString(sum.Sum(nil))})
	return nil
}

const ownerOnly = 0o600
