package severity

// Severity is one step of the scale. Its text is the step's lowercase word. The
// zero value means unknown and is not a step.
type Severity string

const (
	// Trace is the most detailed diagnostic record.
	Trace Severity = "trace"
	// Debug is a record that helps to find a fault.
	Debug Severity = "debug"
	// Info is a record of normal operation.
	Info Severity = "info"
	// Warning is a condition that needs attention and is not a failure.
	Warning Severity = "warning"
	// Error is a failure.
	Error Severity = "error"
	// Fatal is a failure that the source cannot go on after.
	Fatal Severity = "fatal"
)

// The ranks are the numbers of logs v2's LogLevel, which a frame's severity column
// also carries. Zero is left for unknown.
const (
	rankTrace = iota + 1
	rankDebug
	rankInfo
	rankWarning
	rankError
	rankFatal
)

// Valid reports whether s is one of the six steps. The zero value is not.
func (s Severity) Valid() bool { return s.Rank() != 0 }

// Rank returns the place of s on the scale: 1 for Trace up to 6 for Fatal, and 0
// for the zero value and for any other text. A higher rank is more severe.
func (s Severity) Rank() int {
	switch s {
	case Trace:
		return rankTrace
	case Debug:
		return rankDebug
	case Info:
		return rankInfo
	case Warning:
		return rankWarning
	case Error:
		return rankError
	case Fatal:
		return rankFatal
	default:
		return 0
	}
}

// All returns the six steps in rank order. Every call returns a new slice, which
// the caller may change.
func All() []Severity {
	return []Severity{Trace, Debug, Info, Warning, Error, Fatal}
}
