package credentialhttp

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
)

// The source and net/http response body can retain protected internals. As
// with credential.Material, this is rendering hygiene, not protection against
// reflection or a logger that keeps its input rather than its rendering.
type redacted struct{}

func (redacted) String() string   { return "[REDACTED]" }
func (redacted) GoString() string { return "[REDACTED]" }
func (redacted) Format(s fmt.State, _ rune) {
	_, _ = io.WriteString(s, "[REDACTED]")
}
func (redacted) LogValue() slog.Value         { return slog.StringValue("[REDACTED]") }
func (redacted) MarshalJSON() ([]byte, error) { return []byte(`"[REDACTED]"`), nil }
func (redacted) GobEncode() ([]byte, error) {
	return nil, errors.New("cannot gob-encode protected HTTP state")
}
