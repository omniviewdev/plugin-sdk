package contract

import (
	"io/fs"
	"os"
	"strings"
)

// CompareDirectories compares two folders of snapshot files on disk, as CompareFolders does, with the reads kept inside
// the folders: each is opened as a root, so a link in it cannot lead out of it, an entry that is not a regular file is
// never opened, and a file is opened without blocking, so a pipe that is put in place of one between the listing and
// the open cannot hold the comparison up. A path that cannot be opened as a folder is an error, which does not name it.
func CompareDirectories(this, that string) Report {
	first, err := os.OpenRoot(this)
	if err != nil {
		return Report{Err: ErrUnreadable}
	}
	defer first.Close()
	second, err := os.OpenRoot(that)
	if err != nil {
		return Report{Err: ErrUnreadable}
	}
	defer second.Close()
	return CompareFolders(rootFolder{first}, rootFolder{second})
}

// rootFolder is a folder opened as a root. It holds the entries of one level, and opens regular files only.
type rootFolder struct{ root *os.Root }

func (r rootFolder) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) || (name != "." && strings.Contains(name, "/")) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	if name == "." {
		return r.root.Open(".")
	}
	// A link, a pipe or a device is refused here, before anything is opened; the check after the open settles the
	// entry that was swapped in between.
	if listed, err := r.root.Lstat(name); err != nil || !listed.Mode().IsRegular() {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	file, err := r.root.OpenFile(name, os.O_RDONLY|nonBlock, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		file.Close()
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	return file, nil
}
