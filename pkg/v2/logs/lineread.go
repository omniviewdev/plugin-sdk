package logsv2

import (
	"errors"
	"io"
)

// errScanStopped is what scanLines returns when its caller stopped it.
var errScanStopped = errors.New("line scan stopped")

// scanLines reads r to its end, or its first error, and calls emit for every line: its
// timestamp in epoch microseconds, zero when it has none, and its content without the
// timestamp, the line break or a carriage return. The content is only valid until emit
// returns. A line longer than MaxLineBytes comes as several lines. beforeRead is called each
// time the scanner needs more bytes, so that the caller can pass on what it holds before a
// read blocks. emit returns false to stop the scan, which then returns errScanStopped.
func scanLines(r io.Reader, beforeRead func(), emit func(ts int64, content []byte) bool) error {
	return nil
}
