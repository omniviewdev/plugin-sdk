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

// RootedFolder is the directory of root as a folder of snapshot files, for CheckWithFolder, ReadSnapshot and
// CompareFolders, read as CompareDirectories reads one: regular files of that one level only, nothing that leads out of
// the directory, and an open that does not wait for the writer of a pipe put in the place of a file. The caller closes
// root, after the last read.
func RootedFolder(root *os.Root) fs.FS { return rootFolder{root} }

// rootFolder is a folder opened as a root. It holds the entries of one level, and opens regular files only.
type rootFolder struct{ root *os.Root }

// oneLevel refuses a name that is neither the folder nor an entry of it.
func oneLevel(op, name string) error {
	if !fs.ValidPath(name) || strings.Contains(name, "/") {
		return &fs.PathError{Op: op, Path: name, Err: fs.ErrInvalid}
	}
	return nil
}

// Lstat and ReadLink make the folder an fs.ReadLinkFS, so that what an entry is can be asked without opening it.
func (r rootFolder) Lstat(name string) (fs.FileInfo, error) {
	if err := oneLevel("lstat", name); err != nil {
		return nil, err
	}
	return r.root.Lstat(name)
}

func (r rootFolder) ReadLink(name string) (string, error) {
	if err := oneLevel("readlink", name); err != nil {
		return "", err
	}
	return r.root.Readlink(name)
}

func (r rootFolder) Open(name string) (fs.File, error) {
	if err := oneLevel("open", name); err != nil {
		return nil, err
	}
	if name == "." {
		return r.root.Open(".")
	}
	// A link, a pipe or a device is refused here, before anything is opened; the check after the open settles the
	// entry that was swapped in between.
	listed, err := r.root.Lstat(name)
	if err != nil {
		return nil, err // A file that is not there is told apart from one that is not read.
	}
	if !listed.Mode().IsRegular() {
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
