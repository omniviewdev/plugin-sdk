package contract

import (
	"io/fs"
)

// CheckWithFolder is Check with the snapshots of an fs.FS: the reader of CheckWithSnapshots without the directory.
func CheckWithFolder(facts Facts, index Index, folder fs.FS) VerifyReport {
	return check(facts, index, folderDetails(folder))
}

// IndexParses is how many times this process has parsed the embedded index.
func IndexParses() int64 { return indexParses.Load() }
