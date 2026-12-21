// Package cliexit is the one exit contract of the ov command groups.
//
// A command returns an *Error. The ov binary renders it once: with --json as {"error":{"code","message"}} on
// standard output, otherwise as one "code: message" line on the diagnostic stream. The exit status is 0 for
// success, 1 for invalid input, 2 for command usage and 5 for a tool or I/O failure.
package cliexit

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
)

// Exit statuses shared by every ov command.
const (
	StatusInvalid = 1
	StatusUsage   = 2
	StatusFailure = 5
)

// Error is a command failure with an exit status and an optional error object.
type Error struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string { return e.Message }

// Fail returns an error that exits with status and reports code and message.
func Fail(status int, code, message string) error {
	return &Error{Status: status, Code: code, Message: message}
}

// Usage returns a command usage error.
func Usage(message string) error { return Fail(StatusUsage, "usage", message) }

// Exit returns an error that exits with status and writes nothing: the command already reported.
func Exit(status int) error { return Fail(status, "", "") }

// FlagError turns a flag parse failure into a usage error that names no flag or argument.
// Set it with Command.SetFlagErrorFunc.
func FlagError(*cobra.Command, error) error {
	return Usage("invalid command flags; see command help")
}

// Render writes err and returns the exit status. It writes nothing for a nil error or an error with no code.
// args are the raw command-line arguments, scanned for --json. An error that is not an *Error is a usage
// error: cobra may put the executable name or raw arguments in its text, so that text is never shown.
func Render(args []string, out, diagnostics io.Writer, err error) int {
	if err == nil {
		return 0
	}
	var failure *Error
	if !errors.As(err, &failure) {
		failure = &Error{Status: StatusUsage, Code: "usage", Message: "invalid command or arguments; see command help"}
	}
	if failure.Code == "" {
		return failure.Status
	}
	var writeErr error
	if wantsJSON(args) {
		writeErr = json.NewEncoder(out).Encode(struct {
			Error *Error `json:"error"`
		}{Error: failure})
	} else {
		_, writeErr = fmt.Fprintf(diagnostics, "%s: %s\n", failure.Code, SingleLine(failure.Message))
	}
	if writeErr != nil {
		return StatusFailure
	}
	return failure.Status
}

// SingleLine joins the words of message with single spaces.
func SingleLine(message string) string { return strings.Join(strings.Fields(message), " ") }

func wantsJSON(args []string) bool {
	var enabled bool
	for _, arg := range args {
		if arg == "--" {
			break
		}
		if arg == "--json" {
			enabled = true
		} else if value, ok := strings.CutPrefix(arg, "--json="); ok {
			if parsed, err := strconv.ParseBool(value); err == nil {
				enabled = parsed
			}
		}
	}
	return enabled
}
