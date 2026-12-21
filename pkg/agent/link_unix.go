//go:build unix

package agent

import (
	"io/fs"
	"syscall"
)

// openFlags makes LoadDir's opens return at once for a pipe or a device.
const openFlags = syscall.O_NONBLOCK

// hardLinked reports whether a file of the os package has more than one name.
// A second name may be a file outside the bundle that an archive linked in.
// It is defence in depth: a link to a file the plugin can read gives the pack
// nothing the plugin could not copy in.
func hardLinked(_ fs.File, info fs.FileInfo) bool {
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && st.Nlink > 1
}
