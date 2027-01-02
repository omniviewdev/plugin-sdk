// Package query is the search of log lines: a tree, the parser and the printer of its text form, and a Matcher that
// tests one scanned line. A source that searches by itself reads the same tree.
//
//	timeout                 the line holds this text, in any case
//	"timed out"             it holds this phrase
//	-healthz, NOT healthz   it does not
//	service:checkout        the field has exactly this value
//	status:>=500            the field is a number, and at least 500; also >, < and <=
//	took:>200ms             durations and sizes compare too
//	level:>=warn            warning, error or fatal
//	path:/api/*             each * stands for any text
//	status:(500 OR 503)     one of these values
//	trace_id:*              the line has this field
//	/order-\d+ failed/      the line holds a match of this regular expression
//	pattern:"paid <_>"      the message is this text, where each <_> stands for any text
//
// Parts beside each other must all match. OR, NOT and brackets join them in other ways, and OR binds less than a space.
//
// # Rules that are easy to get wrong
//
// -status:500 also finds the lines without a status, because they do not have that value. A field goes by the name that
// the line gave it. level=error is plain text, and so is a URL or std::io: only a name with a colon right after it is a
// field. Any other text is put in quotes, in which \" and \\ stand for the second character. A name may stand in quotes
// too, as in "worker count":5.
//
// level compares by the scale of pkg/severity when its value names a step, and is a field like any other when not, as
// in level:30.
//
// # Matching
//
// A text is looked for in the line as a person reads it, without its color codes, and a field is compared with the
// value that scan found. Matcher.MayMatch looks at the text alone: a caller asks it first, and need not scan the lines
// that it rules out.
package query
