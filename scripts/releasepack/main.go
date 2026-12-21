// Command releasepack packs built ov binaries into release archives and writes SHA256SUMS.
//
// It is called by scripts/release-ov.sh, which a person runs by hand at each SDK tag:
//
//	releasepack -version 0.59.0 -epoch 1767225600 -license LICENSE -out dist darwin/arm64=path/to/ov ...
//
// Each archive is ov_<version>_<os>_<arch>.tar.gz (.zip for windows). It holds the binary and LICENSE, in that order,
// with every file time set to -epoch, no owner and fixed modes, so the same inputs give the same bytes. An archive
// that already exists in -out is never overwritten.
package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	binaryMode = 0o755
	fileMode   = 0o644
)

// supported lists the only platforms ov is released for. It is checked before any name is built from a target, so a
// target can never put a path separator or ".." into an archive name. scripts/release-ov.sh checks the same list.
var supported = map[string]bool{ //nolint:gochecknoglobals // a fixed table
	"darwin/amd64": true, "darwin/arm64": true,
	"linux/amd64": true, "linux/arm64": true,
	"windows/amd64": true, "windows/arm64": true,
}

type options struct {
	version string
	epoch   int64
	license string
	out     string
	targets []target
}

type target struct {
	goos, goarch, binary string
}

type member struct {
	name string
	path string
	mode os.FileMode
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "releasepack:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	flags := flag.NewFlagSet("releasepack", flag.ContinueOnError)
	var opts options
	flags.StringVar(&opts.version, "version", "", "release version, without a leading v")
	flags.Int64Var(&opts.epoch, "epoch", -1, "file time of every archive member, in Unix seconds (not before 1980)")
	flags.StringVar(&opts.license, "license", "", "path of the LICENSE file to pack")
	flags.StringVar(&opts.out, "out", "", "directory for the archives and SHA256SUMS")
	if err := flags.Parse(args); err != nil {
		return err
	}
	for _, spec := range flags.Args() {
		platform, binary, ok := strings.Cut(spec, "=")
		goos, goarch, split := strings.Cut(platform, "/")
		if !ok || !split || goos == "" || goarch == "" || binary == "" {
			return fmt.Errorf("target %q must be <os>/<arch>=<binary>", spec)
		}
		opts.targets = append(opts.targets, target{goos: goos, goarch: goarch, binary: binary})
	}
	return pack(opts)
}

// check refuses options that are wrong before any file is created or read.
func (opts options) check() error {
	if opts.version == "" || strings.HasPrefix(opts.version, "v") || strings.ContainsAny(opts.version, "/_ \t") {
		return fmt.Errorf("version %q must be set, without a leading v, and hold no slash, underscore or space", opts.version)
	}
	if opts.epoch < zipEpochFloor {
		return fmt.Errorf("epoch %d is before 1980, which a zip file cannot hold", opts.epoch)
	}
	if opts.license == "" || opts.out == "" || len(opts.targets) == 0 {
		return errors.New("license, out and at least one target are required")
	}
	seen := make(map[string]bool, len(opts.targets))
	for _, t := range opts.targets {
		platform := t.goos + "/" + t.goarch
		if !supported[platform] {
			return fmt.Errorf("unsupported target %q", platform)
		}
		if seen[platform] {
			return fmt.Errorf("target %q is listed twice", platform)
		}
		seen[platform] = true
	}
	return nil
}

func pack(opts options) error {
	if err := opts.check(); err != nil {
		return err
	}
	modified := time.Unix(opts.epoch, 0).UTC()
	sums := make(map[string]string, len(opts.targets))
	for _, t := range opts.targets {
		binaryName := "ov"
		archiveExt := ".tar.gz"
		if t.goos == "windows" {
			binaryName = "ov.exe"
			archiveExt = ".zip"
		}
		name := fmt.Sprintf("ov_%s_%s_%s%s", opts.version, t.goos, t.goarch, archiveExt)
		members := []member{
			{name: binaryName, path: t.binary, mode: binaryMode},
			{name: "LICENSE", path: opts.license, mode: fileMode},
		}
		var sum string
		var err error
		if t.goos == "windows" {
			sum, err = writeArchive(filepath.Join(opts.out, name), members, modified, writeZip)
		} else {
			sum, err = writeArchive(filepath.Join(opts.out, name), members, modified, writeTar)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		sums[name] = sum
	}
	sumsPath := filepath.Join(opts.out, "SHA256SUMS")
	return writeNew(sumsPath, fileMode, func(w io.Writer) error {
		for _, name := range slices.Sorted(maps.Keys(sums)) {
			if _, err := fmt.Fprintf(w, "%s  %s\n", sums[name], name); err != nil {
				return err
			}
		}
		return nil
	})
}

// zipEpochFloor is 1980-01-01T00:00:00Z, the earliest time a zip file records.
const zipEpochFloor = 315532800

type archiveWriter func(w io.Writer, members []member, modified time.Time) error

// writeArchive writes members to a new file at path and returns the SHA-256 of its bytes, in hex.
func writeArchive(path string, members []member, modified time.Time, write archiveWriter) (string, error) {
	hash := sha256.New()
	err := writeNew(path, fileMode, func(w io.Writer) error {
		return write(io.MultiWriter(w, hash), members, modified)
	})
	if err != nil {
		return "", err
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func writeTar(w io.Writer, members []member, modified time.Time) error {
	compressed, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return err
	}
	archive := tar.NewWriter(compressed)
	for _, m := range members {
		if err = addTar(archive, m, modified); err != nil {
			return err
		}
	}
	return errors.Join(archive.Close(), compressed.Close())
}

func addTar(archive *tar.Writer, m member, modified time.Time) error {
	file, size, err := openMember(m)
	if err != nil {
		return err
	}
	defer file.Close()
	header := &tar.Header{
		Typeflag: tar.TypeReg,
		Name:     m.name,
		Mode:     int64(m.mode),
		Size:     size,
		ModTime:  modified,
		Format:   tar.FormatUSTAR,
	}
	if err = archive.WriteHeader(header); err != nil {
		return err
	}
	_, err = io.Copy(archive, file)
	return err
}

func writeZip(w io.Writer, members []member, modified time.Time) error {
	archive := zip.NewWriter(w)
	for _, m := range members {
		if err := addZip(archive, m, modified); err != nil {
			return err
		}
	}
	return archive.Close()
}

func addZip(archive *zip.Writer, m member, modified time.Time) error {
	file, _, err := openMember(m)
	if err != nil {
		return err
	}
	defer file.Close()
	header := &zip.FileHeader{Name: m.name, Method: zip.Deflate, Modified: modified}
	header.SetMode(m.mode)
	entry, err := archive.CreateHeader(header)
	if err != nil {
		return err
	}
	_, err = io.Copy(entry, file)
	return err
}

// openMember opens a member that is a regular file and not a link. The path is checked with Lstat first, so a link
// is refused rather than followed, and the opened file must be the file that was checked.
func openMember(m member) (*os.File, int64, error) {
	checked, err := os.Lstat(m.path)
	if err != nil {
		return nil, 0, err
	}
	if !checked.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s is not a regular file (a link or a directory is refused)", m.path)
	}
	file, err := os.Open(m.path)
	if err != nil {
		return nil, 0, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, 0, err
	}
	if !info.Mode().IsRegular() || !os.SameFile(checked, info) {
		file.Close()
		return nil, 0, fmt.Errorf("%s changed while it was opened", m.path)
	}
	return file, info.Size(), nil
}

// writeNew creates path, which must not exist, and fills it.
func writeNew(path string, mode os.FileMode, fill func(io.Writer) error) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if err = fill(file); err != nil {
		return errors.Join(err, file.Close(), os.Remove(path))
	}
	return file.Close()
}
