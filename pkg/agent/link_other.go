//go:build !unix

package agent

import "io/fs"

// hardLinked reports false: on Windows and the other systems that are not
// Unix, the os package's file info does not carry the link count, so a file
// with a second name is not seen.
func hardLinked(fs.FileInfo) bool { return false }
