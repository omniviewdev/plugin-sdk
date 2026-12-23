package pack

import (
	"archive/tar"
	"compress/gzip"
	"context"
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
	"strconv"
	"strings"

	"github.com/omniviewdev/plugin-sdk/pkg/contract"
)

// The bounds of an archive that is read: its bytes, compressed and not, its entries and the bytes of one name.
const (
	maxArchiveBytes   = 1 << 30
	maxArchiveEntries = 16384
	maxNameBytes      = 1024
	// maxPartBytes is the longest part of a path that the file systems of a host hold.
	maxPartBytes = 255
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
	notWhole   = "is not a whole tar.gz"
	tooLarge   = "is larger than an archive may be"
	tooMany    = "holds more entries than an archive may"
	irregular  = "holds an entry that is not a regular file"
	namedTwice = "holds a name that is not fit, or one name twice"
)

// spooled is a binary of an archive, written to a file of its own so that its build info can be read.
type spooled struct {
	name, path, digest string
	mode               int64
}

// contents is what one pass over an archive keeps: every name, the data members in memory, and the binaries and the
// files of the UI in files of the spool folder.
type contents struct {
	members  []Member
	data     map[string][]byte
	assets   map[string]string
	binaries []spooled
}

// read gives a file that the archive holds, of at most limit bytes.
func (c contents) read(name string, limit int) ([]byte, error) {
	if data, held := c.data[name]; held {
		if len(data) > limit {
			return nil, fmt.Errorf("pack: %q: %w", name, errTooLarge)
		}
		return data, nil
	}
	if file, held := c.assets[name]; held {
		return readFile(filepath.Dir(file), filepath.Base(file), limit)
	}
	return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
}

// archiveReader reads one archive, or the folder of an unpacked one. It extracts nothing: a member is held in memory or
// written to a file of the spool folder that has a name of its own.
type archiveReader struct {
	limits archiveLimits
	spool  string
	found  contents
	// entries counts those read, declared the bytes of their headers and held those of the data in memory.
	entries, spooled int
	declared, held   int64
}

// readArchive reads the archive or the plugin folder at path, writing what it spools to the folder spool.
func readArchive(ctx context.Context, path, spool string, limits archiveLimits) (contents, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|openFlags, 0)
	if err != nil {
		return contents{}, err
	}
	r := &archiveReader{
		limits: limits, spool: spool,
		found: contents{members: nil, data: map[string][]byte{}, assets: map[string]string{}, binaries: nil},
	}
	err = r.open(ctx, file, path)
	if err = errors.Join(err, file.Close()); err != nil {
		return contents{}, err
	}
	if checkLayout(r.found.members) != nil {
		return contents{}, refuseArchive(namedTwice)
	}
	return r.found, nil
}

func (r *archiveReader) open(ctx context.Context, file *os.File, path string) error {
	info, err := file.Stat()
	switch {
	case err != nil:
		return err
	case info.IsDir():
		return r.folder(ctx, path)
	case !info.Mode().IsRegular():
		return refuseArchive("is not a regular file")
	case info.Size() > r.limits.bytes:
		return refuseArchive(tooLarge)
	}
	return r.archive(ctx, file)
}

func (r *archiveReader) archive(ctx context.Context, source io.Reader) error {
	compressed, err := gzip.NewReader(source)
	if err != nil {
		return refuseArchive(notWhole)
	}
	// One byte over the bound tells a stream that reaches it from one that ends at it.
	stream := &io.LimitedReader{R: compressed, N: r.limits.bytes + 1}
	err = r.tarred(ctx, tar.NewReader(stream))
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
	return nil
}

// tarred reads every entry. An error that is not an *ArchiveError or a file's is of a stream that is not an archive.
func (r *archiveReader) tarred(ctx context.Context, archive *tar.Reader) error {
	for {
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
		if err = r.entry(header, archive); err != nil {
			return err
		}
	}
}

// folder reads a plugin folder as an archive of it would be read. A batch of names is held at a time, and nothing is
// followed out of the folder.
func (r *archiveReader) folder(ctx context.Context, dir string) (err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, root.Close()) }()
	return r.walk(ctx, root, ".")
}

const batch = 256

func (r *archiveReader) walk(ctx context.Context, root *os.Root, dir string) (err error) {
	file, err := root.Open(filepath.FromSlash(dir))
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	for {
		entries, unread := file.ReadDir(batch)
		for _, entry := range entries {
			if err = ctx.Err(); err != nil {
				return err
			}
			if err = r.listed(ctx, root, path.Join(dir, entry.Name()), entry); err != nil {
				return err
			}
		}
		switch {
		case errors.Is(unread, io.EOF):
			return nil
		case unread != nil:
			return unread
		}
	}
}

func (r *archiveReader) listed(ctx context.Context, root *os.Root, name string, entry fs.DirEntry) (err error) {
	info, err := entry.Info()
	if err != nil {
		return err
	}
	if !info.IsDir() && !info.Mode().IsRegular() {
		return refuseArchive(irregular)
	}
	// The header that an archive of the folder would have: its mode keeps the special bits.
	header, err := tar.FileInfoHeader(info, "")
	if err != nil {
		return err
	}
	header.Name = name
	if info.IsDir() {
		// The name is bounded before the folder is entered, which bounds how deep the walk goes.
		if err = r.entry(header, nil); err != nil {
			return err
		}
		return r.walk(ctx, root, name)
	}
	file, err := root.OpenFile(filepath.FromSlash(name), os.O_RDONLY|openFlags, 0)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return errors.Join(err, errChanged)
	}
	return r.entry(header, io.LimitReader(file, header.Size))
}

// longPart reports whether a part of the path is over maxPartBytes.
func longPart(name string) bool {
	for part := range strings.SplitSeq(name, "/") {
		if len(part) > maxPartBytes {
			return true
		}
	}
	return false
}

// entry takes one entry. Its count, its name and its size are bounded before anything is kept of it.
func (r *archiveReader) entry(header *tar.Header, body io.Reader) error {
	if r.entries++; r.entries > r.limits.entries {
		return refuseArchive(tooMany)
	}
	folder := header.Typeflag == tar.TypeDir
	if !folder && header.Typeflag != tar.TypeReg {
		return refuseArchive(irregular)
	}
	// A plain tar of a folder writes its names under one ./, the folder itself among them.
	name := strings.TrimPrefix(header.Name, "./")
	if folder {
		name = strings.TrimSuffix(name, "/")
		if name == "" || name == "." {
			return nil
		}
	}
	if len(name) > maxNameBytes || !fs.ValidPath(name) || name == "." || longPart(name) {
		return refuseArchive("holds a path that is not fit, or not inside it")
	}
	// The name is copied so that nothing of the header is held with it. The mode is as the header has it, which is
	// what a host tests.
	member := Member{Name: strings.Clone(name), folder: folder, mode: header.Mode}
	if folder {
		r.found.members = append(r.found.members, member)
		return nil
	}
	// A header can claim more bytes than the stream holds, so it is bounded before anything is made of it.
	if header.Size > r.limits.bytes-r.declared {
		return refuseArchive(tooLarge)
	}
	r.declared += header.Size
	r.found.members = append(r.found.members, member)
	return r.keep(member, header.Size, body)
}

func (r *archiveReader) keep(member Member, size int64, body io.Reader) error {
	name := member.Name
	switch {
	case name == "bin/plugin" || name == "bin/plugin"+windowsExt:
		return r.binary(member, body)
	case strings.HasPrefix(name, "assets/"):
		file, _, err := r.write(body)
		r.found.assets[name] = file
		return err
	case (name == manifestName || name == contract.FactsFile) && size > maxManifestBytes:
		return refuseArchive("holds a manifest or facts larger than they may be")
	case size > maxDataBytes-r.held:
		return refuseArchive("holds more data than an archive may")
	}
	data, err := io.ReadAll(body)
	r.held += int64(len(data))
	r.found.data[name] = data
	return err
}

func (r *archiveReader) binary(member Member, body io.Reader) error {
	// The second entry of one name is refused with the names, after the pass.
	if slices.ContainsFunc(r.found.binaries, func(b spooled) bool { return b.name == member.Name }) {
		return nil
	}
	file, digest, err := r.write(body)
	r.found.binaries = append(r.found.binaries,
		spooled{name: member.Name, path: file, digest: digest, mode: member.mode})
	return err
}

// write spools body to a new file and gives its path and digest.
func (r *archiveReader) write(body io.Reader) (string, string, error) {
	r.spooled++
	name := filepath.Join(r.spool, strconv.Itoa(r.spooled))
	file, err := os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, ownerOnly)
	if err != nil {
		return "", "", err
	}
	sum := sha256.New()
	_, err = io.Copy(io.MultiWriter(file, sum), body)
	if err = errors.Join(err, file.Close()); err != nil {
		return "", "", err
	}
	return name, hex.EncodeToString(sum.Sum(nil)), nil
}

const ownerOnly = 0o600
