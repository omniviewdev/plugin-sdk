//go:build windows

package agent

import (
	"io/fs"
	"os"

	"golang.org/x/sys/windows"
)

// openFlags is empty: a Windows folder holds no pipe, and os.Root does not
// open the reserved device names.
const openFlags = 0

// hardLinked reports whether an open file of the os package has more than one
// name, from the link count of its handle; a handle that cannot be read is
// treated as linked. A second name may be a file outside the bundle that an
// archive linked in. It is defence in depth: a link to a file the plugin can
// read gives the pack nothing the plugin could not copy in.
func hardLinked(file fs.File, _ fs.FileInfo) bool {
	f, ok := file.(*os.File)
	if !ok {
		return false
	}
	var data windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(windows.Handle(f.Fd()), &data); err != nil {
		return true
	}
	return data.NumberOfLinks > 1
}
