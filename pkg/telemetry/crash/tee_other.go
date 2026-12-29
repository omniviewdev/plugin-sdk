//go:build !(linux || darwin || freebsd || netbsd || openbsd || dragonfly)

package crash

import (
	"errors"
	"io"
	"os"
)

// stderrTee does not exist on this platform: Options.TeeStderr is ignored.
type stderrTee struct{}

func newStderrTee() (*stderrTee, error) { return nil, nil }

func (*stderrTee) childFile() *os.File { return nil }
func (*stderrTee) engage() error       { return nil }
func (*stderrTee) abort()              {}
func (*stderrTee) restore()            {}

func teeReader() (io.Reader, error) {
	return nil, errors.New("crash monitor: stderr tee is not supported on this platform")
}
