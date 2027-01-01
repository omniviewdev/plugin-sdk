// Package scan reads one line of text, such as a log line, in one pass over its bytes. It finds the format, the level,
// the time, the message, the fields, and the places to color. It knows no source, no plugin and no window, so the host,
// plugins and ov read every line in the same way.
//
//	keys := scan.NewKeys()
//	scanner := scan.NewScanner(keys)
//	var record scan.Record
//	for line := range lines {
//		scanner.Scan(line, &record)
//		for _, field := range record.Fields {
//			use(keys.Name(field.Key), record.Bytes(line, field.Value))
//		}
//	}
//
// # Places and texts
//
// A Record holds places in the line and no text. A place is a Range of bytes, and always one in the line as it was
// given, color codes included. The Spans are in order, do not overlap and cut no character in two, so a view draws a
// line by walking over them. What lies between them is plain text.
//
// A Text is a place in the line too, unless what it says differs from what the line writes: a quoted string with
// escapes in it, a value with a color code inside, or a duration whose unit only the format knows. Such a text is kept
// in Record.Own, and Record.Bytes reads either.
//
// # Formats
//
// JSON, klog, and the common and combined access log are tried in this order, and each refuses another line by its
// first bytes. Every other line is free text: times, numbers, durations, sizes, addresses, ids, URLs, paths, quoted
// strings and pairs of a key and a value stand out in it, and a line that is mostly such pairs is logfmt. A line is
// read by itself. What was read before it changes nothing, so a log may mix formats, as a program does that writes
// JSON while one of its libraries writes klog, and a line that is read again gives the same record.
//
// A JSON line that breaks off in the middle is free text, in which most of its fields are still found.
//
// # The level
//
// The level is a step of pkg/severity, from the first of these that says one:
//
//  1. The source, when it states a level. Its caller sets Record.Level after Scan.
//  2. The header of klog, or a field of the line itself: level, lvl, severity and a few more names, in any case. The
//     whole value must name a step. A number names none, because 30 is info in pino and warning in Python.
//  3. The first level word in the first 256 bytes of a free text, or of the message of another format. Words such as
//     error count anywhere but inside a longer name, a file or a path. Short ones such as ERR count in capitals, in
//     brackets or before a colon.
//
// An access log states no level. Its level is derived from the status, and FlagLevelDerived says so. Every other line
// has the zero value, unknown.
//
// # Time
//
// The time is the one of the field that holds it, or the one at the start of a free text. A time without a zone is read
// as UTC, and FlagZoneAssumed says so. A time without a year, as klog and syslog write it, gets the year that brings it
// closest to Scanner.Near.
//
// # Color codes
//
// The color codes of the writer are left out before the line is read, and the places are turned back into places in the
// line afterwards. Each code is a span of KindEscape, which is not drawn, and the spans after it name the style that it
// sets, which wins over the color of their kind. Other escape sequences, such as a cursor move, a title or a link, are
// spans of KindEscape too, and do nothing.
//
// # Limits
//
// MaxLine, MaxFields, MaxDepth and MaxKey bound the work for one line, and the work grows with the length of the line
// and no faster. A line past a limit keeps what was found before it, and FlagCut says so. MaxKeys bounds the names that
// one Keys holds.
//
// # Entries of several lines
//
// Traces says which lines belong to one stack trace. It is apart from Scan, which looks at one line.
package scan
