package logsv2

import (
	"context"
	"errors"
	"io"

	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

func resourceError(code, detail string) error { return resourcev2.NewError(code, detail) }

// permanentCodes are the failure classes that no retry can cure.
var permanentCodes = map[string]struct{}{
	"NOT_FOUND":         {},
	"FORBIDDEN":         {},
	"PERMISSION_DENIED": {},
	"UNAUTHORIZED":      {},
	"INVALID_REQUEST":   {},
	"INVALID_INPUT":     {},
	"UNSUPPORTED":       {},
}

// classify names the class of a failure of a source's stream, with the SDK's own error
// codes, and says whether it is permanent: failed at once, no retry. Every other class, and
// every error that carries none (a transport error), is transient.
func classify(err error) (code string, permanent bool) {
	code = resourcev2.ErrorCode(err)
	_, permanent = permanentCodes[code]
	return code, permanent
}

// isCleanEnd reports whether a reader's result is the end of its stream.
func isCleanEnd(err error) bool { return err == nil || errors.Is(err, io.EOF) }

// isCancellation reports whether an error is only the end of a context.
func isCancellation(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}
