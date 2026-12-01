package logsv2

import (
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

// endedReason reports whether err is, or wraps, an EndedError, and gives its reason as the plugin
// wrote it. A kind may return the error as a value or as a pointer.
func endedReason(err error) (string, bool) {
	var value EndedError
	if errors.As(err, &value) {
		return value.Reason, true
	}
	var pointer *EndedError
	if errors.As(err, &pointer) && pointer != nil {
		return pointer.Reason, true
	}
	return "", false
}
