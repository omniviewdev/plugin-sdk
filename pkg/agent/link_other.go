//go:build !unix && !windows

package agent

import "io/fs"

// openFlags is empty: these systems have no non-blocking open in package os.
const openFlags = 0

// hardLinked reports false: on the systems that are neither Unix nor Windows,
// the os package does not report a link count. The check is defence in depth:
// a link to a file the plugin can read gives the pack nothing the plugin could
// not copy in.
func hardLinked(fs.File, fs.FileInfo) bool { return false }
