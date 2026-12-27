// Package scaffold writes new files for ov's scaffold commands so that a failed run takes back what it made and
// nothing else.
package scaffold

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	fileMode = 0o644
	dirMode  = 0o755
	// tempAttempts bounds the random names tried for a temporary file.
	tempAttempts = 16
)

// DisplayName turns a plugin id such as my-plugin into My Plugin.
func DisplayName(id string) string {
	words := strings.FieldsFunc(id, func(r rune) bool { return r == '-' || r == '.' })
	for i, word := range words {
		words[i] = strings.ToUpper(word[:1]) + word[1:]
	}
	return strings.Join(words, " ")
}

// OpenCreated opens the folder name that Mkdir just made in parent, as a root of its own, and checks that it is
// that folder and not something swapped in for it. It returns the identity of the folder it opened.
func OpenCreated(parent *os.Root, name string) (*os.Root, os.FileInfo, error) {
	stated, err := parent.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !stated.IsDir() {
		return nil, nil, fmt.Errorf("%s must be a folder, not a link", name)
	}
	root, err := parent.OpenRoot(name)
	if err != nil {
		return nil, nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(stated, opened) {
		root.Close()
		return nil, nil, fmt.Errorf("%s changed while opening", name)
	}
	return root, opened, nil
}

// RemoveIfSame removes name, a slash path, from root only if it is still the file or folder that want describes, and,
// for a folder, only if it is empty. Anything else at the name is not ov's.
func RemoveIfSame(root *os.Root, name string, want os.FileInfo) {
	if want == nil {
		return
	}
	if current, err := root.Lstat(filepath.FromSlash(name)); err == nil && os.SameFile(want, current) {
		_ = root.Remove(filepath.FromSlash(name))
	}
}

// Creator creates the files and folders of one run in Root, and remembers each one it made, by its name and by its
// identity. A failed run removes those and nothing else: it never removes an entry that was there before it, that
// another creator made, or that someone put at the name of one of its own.
type Creator struct {
	Root *os.Root
	// Before, when set, is called with the name of each file or folder just before the Creator creates it. It is a
	// seam for tests.
	Before func(root *os.Root, name string)
	// created holds the entries, in the order they were made.
	created []entry
}

type entry struct {
	name string
	info os.FileInfo
}

func (c *Creator) before(name string) {
	if c.Before != nil {
		c.Before(c.Root, name)
	}
}

// Mkdir creates the folder name, a slash path, which must not exist.
func (c *Creator) Mkdir(name string) error {
	c.before(name)
	native := filepath.FromSlash(name)
	if err := c.Root.Mkdir(native, dirMode); err != nil {
		return err
	}
	// The identity is taken from a handle on the folder.
	var info os.FileInfo
	folder, err := c.Root.Open(native)
	if err == nil {
		info, err = folder.Stat()
		err = errors.Join(err, folder.Close())
	}
	if err != nil {
		// Not recorded yet, so it goes now: what is just made is empty, and Remove takes no other folder.
		if now, statErr := c.Root.Lstat(native); statErr == nil && now.IsDir() {
			_ = c.Root.Remove(native)
		}
		return err
	}
	c.created = append(c.created, entry{name: name, info: info})
	return nil
}

// EnsureDir makes sure that the folder name, a slash path, exists, making each folder of it that does not. A name
// that exists and is not a folder, a link included, is an error. The folders it makes are recorded.
func (c *Creator) EnsureDir(name string) error {
	parts := strings.Split(name, "/")
	for i := range parts {
		prefix := strings.Join(parts[:i+1], "/")
		info, err := c.Root.Lstat(filepath.FromSlash(prefix))
		switch {
		case err == nil && info.IsDir():
		case err == nil:
			return fmt.Errorf("%s is not a folder", prefix)
		case errors.Is(err, fs.ErrNotExist):
			if mkdirErr := c.Mkdir(prefix); mkdirErr != nil {
				return mkdirErr
			}
		default:
			return err
		}
	}
	return nil
}

// CreateFile creates the file name, a slash path, and writes data to it. The file must not exist.
func (c *Creator) CreateFile(name string, data []byte) error {
	c.before(name)
	file, err := c.Root.OpenFile(filepath.FromSlash(path.Clean(name)), os.O_WRONLY|os.O_CREATE|os.O_EXCL, fileMode)
	if err != nil {
		return err
	}
	info, err := file.Stat()
	if err != nil {
		return errors.Join(err, file.Close())
	}
	c.created = append(c.created, entry{name: name, info: info})
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}

// CreateTemp creates a new file at the top of Root, so that a rename from it stays inside one folder, under a random
// name that begins with prefix and that no existing file has: a name that exists is skipped, never reused.
func (c *Creator) CreateTemp(prefix string, perm os.FileMode) (*os.File, string, error) {
	for range tempAttempts {
		name := prefix + rand.Text() + ".tmp"
		c.before(name)
		file, err := c.Root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return nil, "", err
		}
		info, statErr := file.Stat()
		if statErr != nil {
			return nil, "", errors.Join(statErr, file.Close())
		}
		c.created = append(c.created, entry{name: name, info: info})
		return file, name, nil
	}
	return nil, "", errors.New("no free name for a temporary file")
}

// Renamed forgets the entry made last: its file was renamed over another and is that file now.
func (c *Creator) Renamed() { c.created = c.created[:len(c.created)-1] }

// Empty reports whether the run has created nothing.
func (c *Creator) Empty() bool { return len(c.created) == 0 }

// Rollback removes what this run made, the latest first, if it is still what this run made. A folder goes only
// when it is empty.
func (c *Creator) Rollback() {
	for i := len(c.created) - 1; i >= 0; i-- {
		RemoveIfSame(c.Root, c.created[i].name, c.created[i].info)
	}
	c.created = nil
}
