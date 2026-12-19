package log

import "io"

// NewDefaultHCLBackendTo builds the default backend writing to output.
func NewDefaultHCLBackendTo(name string, level Level, output io.Writer, jsonFormat bool) *HCLBackend {
	return newDefaultHCLBackend(name, level, output, jsonFormat)
}
