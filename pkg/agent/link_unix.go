//go:build unix

package agent

import (
	"io/fs"
	"syscall"
)

// hardLinked reports whether a file of the os package has more than one name.
// A second name may be a file outside the bundle that an archive linked in.
func hardLinked(info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink > 1
}
