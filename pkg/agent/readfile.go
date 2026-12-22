package agent

import (
	"errors"
	"io"
	"os"
	"path/filepath"
)

var (
	// ErrNotRegular says that a file is not a regular file with one name: a folder, a pipe, a device, or a file
	// that has another name.
	ErrNotRegular = errors.New("not a regular file")
	// ErrTooLarge says that a file is above the bound it was read with.
	ErrTooLarge = errors.New("above its bound")
)

// ReadRegularFile reads the file name, a slash path, from root, for a host or a tool that reads a file of a pack
// again after Load checked it (a reference is read on demand). It opens the file the way LoadDir does, without
// blocking, so that a pipe swapped in for the file is refused and does not hold the caller; it refuses a file that
// is not a regular file with one name or that is above limit, by the size of the open file and by the bytes read;
// and it never reads more than limit bytes. The caller still compares the bytes with the digest that Load gave:
// the text rules held for those bytes only.
func ReadRegularFile(root *os.Root, name string, limit int64) ([]byte, error) {
	file, err := root.OpenFile(filepath.FromSlash(name), os.O_RDONLY|openFlags, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	switch {
	case err != nil:
		return nil, err
	case !info.Mode().IsRegular(), hardLinked(file, info):
		return nil, ErrNotRegular
	case info.Size() > limit:
		return nil, ErrTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	switch {
	case err != nil:
		return nil, err
	case int64(len(data)) > limit:
		return nil, ErrTooLarge
	}
	return data, nil
}
