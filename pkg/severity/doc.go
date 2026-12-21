// Package severity is the one scale for logs, events and findings.
//
// The scale has six steps, from the quietest to the loudest: Trace, Debug, Info,
// Warning, Error and Fatal. A step is a Severity, and its text is the lowercase
// word. Rank gives a step its place on the scale, 1 for Trace up to 6 for Fatal.
// Those are the numbers of logs v2's LogLevel, so the two scales agree and one
// scale has one set of numbers: the severity column of a signals frame carries
// Rank as its code.
//
// The zero value, the empty text, means unknown. It is not a step: Valid is false
// and Rank is 0 for it, and a signals frame stores it as a null, never as a level.
// Text that is not one of the six words is not a step either, whatever its case or
// its spelling. This package maps no other scale's text to a step; the code that
// owns another scale maps it, as set out below. The one text it reads is a log
// line, by Detect, set out at the end.
//
// A rule that belongs to one consumer stays with that consumer. A consumer that
// accepts fewer steps than the scale has refuses the others itself.
//
// # Other scales
//
// No code here maps another scale. These are the mappings every package that owns
// one applies, so that the scales stay one:
//
//   - Logs v2's LogLevel has the same six steps and the same numbers. Its warn is
//     Warning.
//   - The resource API's EventSeverity has three values: normal is Info, warning is
//     Warning and error is Error.
//   - A Kubernetes event type is Normal or Warning: Normal is Info and Warning is
//     Warning.
//   - Problems keeps its three levels, error, warning and info. They are Error,
//     Warning and Info, and going the other way Fatal is Problems' error as well as
//     Error.
//
// # Detecting a step in a log line
//
// Detect returns the step that a line of log text says about itself, or the zero
// value when it says none or when it is not sure. It reads klog's header, a JSON or
// logfmt level key anywhere in the line, and a level word in the first 256 bytes,
// steps over ANSI escapes, and allocates nothing. The whole value of a key must name
// a step, and text inside a quoted value is never a key. A word inside another word
// is no match. A number is not read, because pino, Python and syslog use different
// numbers for the same step, and neither is a syslog priority. It is the one
// detector that the SDK's readers and a host-native provider share, so that a line
// has the same step wherever it is read.
package severity
