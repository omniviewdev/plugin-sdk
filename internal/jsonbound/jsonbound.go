// Package jsonbound bounds JSON text before a decoder makes anything of it.
package jsonbound

// LongLiteral reports whether a string literal of the JSON text holds more than limit bytes between its quotes. It
// reads the text where it lies, so a caller refuses such a string before a decoder copies or makes it.
func LongLiteral(data []byte, limit int) bool {
	start := -1
	for i := 0; i < len(data); i++ {
		switch {
		case data[i] == '"' && start < 0:
			start = i + 1
		case data[i] == '"':
			if i-start > limit {
				return true
			}
			start = -1
		case data[i] == '\\' && start >= 0:
			i++
		}
	}
	return false
}
