package scan

import (
	"bytes"
	"encoding/binary"
	"strconv"
	"unicode"
	"unicode/utf8"
)

const (
	esc = 0x1b
	bel = 0x07
	// maxStyles is how many styles a span can name.
	maxStyles = 255
)

// Color is a color that the writer of a line chose. Zero is the color that the view uses by itself. Otherwise the top
// byte says what the rest is: PaletteColor for a number of the 256 colors of a terminal, TrueColor for 0xRRGGBB.
type Color uint32

// What the rest of a Color is.
const (
	PaletteColor Color = 1 << 24
	TrueColor    Color = 2 << 24
)

// Style is how the writer of a line drew a part of it, by the color codes before that part.
type Style struct {
	Text, Background               Color
	Bold, Faint, Italic, Underline bool
}

// run is a stretch of the line between two color codes. text is where it begins in the text that is read, and line
// where it begins in the line.
type run struct {
	text, line uint32
	style      uint8
}

// strip puts the line without its escape sequences at the start of Own, notes where each piece stood, and reads from
// there. Color codes set the style of what follows. The other sequences, such as a cursor move or a title, are left out
// and do nothing. It returns what is to be checked for hidden characters.
func (s *Scanner) strip(line []byte) []byte {
	r := s.r
	r.Flags |= FlagColored
	s.runs = append(s.runs[:0], run{text: 0, line: 0, style: 0})
	var style Style
	i := 0
	for i < len(line) && len(r.Own) <= MaxLine && len(s.runs) < maxSpans {
		n := bytes.IndexByte(line[i:], esc)
		if n < 0 {
			n = len(line) - i
		}
		n = min(n, MaxLine+1-len(r.Own))
		r.Own = append(r.Own, line[i:i+n]...)
		i += n
		if i == len(line) || line[i] != esc {
			break
		}
		end := escapeEnd(line, i)
		if codes := line[i:end]; codes[len(codes)-1] == 'm' && codes[1] == '[' {
			style.set(codes[2 : len(codes)-1])
		}
		i = end
		next := span(len(r.Own), i)
		s.runs = append(s.runs, run{text: next.Start, line: next.End, style: s.style(style)})
	}
	s.short = i < len(line) || len(r.Own) > MaxLine
	r.Own = head(r.Own)
	r.clean = span(0, len(r.Own)).End
	s.text = r.Own
	if s.short {
		return line
	}
	return s.text
}

// style returns the number of a style, which it adds when it is new.
func (s *Scanner) style(style Style) uint8 {
	if style == (Style{}) {
		return 0
	}
	n := 0
	for n < len(s.r.Styles) && s.r.Styles[n] != style {
		n++
	}
	if n == maxStyles {
		return 0
	}
	if n == len(s.r.Styles) {
		s.r.Styles = append(s.r.Styles, style)
	}
	return uint8(n + 1)
}

// escapeEnd returns the index after the escape sequence that begins at line[i]. An ESC that begins none is a sequence
// of itself.
func escapeEnd(line []byte, i int) int {
	i++
	if i == len(line) {
		return i
	}
	switch line[i] {
	case '[':
		for i++; i < len(line) && line[i] >= 0x20 && line[i] <= 0x3f; i++ { //nolint:revive // Parameters.
		}
		if i < len(line) && line[i] >= 0x40 && line[i] <= 0x7e {
			i++
		}
	case ']': // a title or a link, up to BEL or ESC \
		end := i
		for end < len(line) && line[end] != bel && line[end] != esc {
			end++
		}
		switch {
		case end < len(line) && line[end] == bel:
			return end + 1
		case end+1 < len(line) && line[end+1] == '\\':
			return end + len(`\`) + 1
		}
	default: // such as ESC ( B, which picks a set of characters
		rest := bytes.TrimLeft(line[i:], "!\"#$%&'()*+,-./")
		if end := len(line) - len(rest); end > i && len(rest) > 0 && rest[0] >= 0x30 && rest[0] <= 0x7e {
			return end + 1
		}
	}
	return i
}

// The numbers of a color code.
const (
	sgrBold, sgrFaint, sgrItalic, sgrUnderline = 1, 2, 3, 4
	sgrNotBoldOrFaint                          = 22
	sgrNotItalic, sgrNotUnderline              = 23, 24

	// Each of these is the first of several.
	sgrText, sgrBackground             = 30, 40
	sgrBrightText, sgrBrightBackground = 90, 100
	sgrColors                          = 8 // how many colors follow each of them, and the number that says more follows
	sgrPalette, sgrTrue                = 5, 2
)

// set applies the numbers of a color code. A number that is not a color, bold, faint, italic or underlined, such as
// blinking or hidden text, changes nothing.
func (st *Style) set(codes []byte) {
	for more := true; more; {
		var n int
		n, codes, more = parameter(codes, bytes.HasPrefix(codes, []byte("38:")) || bytes.HasPrefix(codes, []byte("48:")))
		switch {
		case n == 0:
			*st = Style{}
		case n == sgrBold:
			st.Bold = true
		case n == sgrFaint:
			st.Faint = true
		case n == sgrItalic:
			st.Italic = true
		case n == sgrUnderline:
			st.Underline = true
		case n == sgrNotBoldOrFaint:
			st.Bold, st.Faint = false, false
		case n == sgrNotItalic:
			st.Italic = false
		case n == sgrNotUnderline:
			st.Underline = false
		case n >= sgrText && n <= sgrText+sgrColors+1:
			codes, more = pick(&st.Text, n-sgrText, codes, more)
		case n >= sgrBackground && n <= sgrBackground+sgrColors+1:
			codes, more = pick(&st.Background, n-sgrBackground, codes, more)
		case n >= sgrBrightText && n < sgrBrightText+sgrColors:
			st.Text = PaletteColor | Color(n-sgrBrightText+sgrColors)
		case n >= sgrBrightBackground && n < sgrBrightBackground+sgrColors:
			st.Background = PaletteColor | Color(n-sgrBrightBackground+sgrColors)
		}
	}
}

// pick sets a color by the last digit of its number: one of the first eight, one that the next numbers say, or none.
// Those numbers stand between semicolons, as 38;2;1;2;3, or between colons, as 38:2:1:2:3 or 38:2::1:2:3, where the
// number of a color space may come first.
func pick(color *Color, n int, codes []byte, more bool) ([]byte, bool) {
	if n < sgrColors {
		*color = PaletteColor | Color(n) //nolint:gosec // Below 8.
		return codes, more
	}
	if n > sgrColors {
		*color = 0
		return codes, more
	}
	n, codes, more = parameter(codes, true)
	size := 0
	switch n {
	case sgrPalette:
		size, *color = 1, PaletteColor
	case sgrTrue:
		size, *color = 3, TrueColor
		if group, _, _ := bytes.Cut(codes, []byte{';'}); bytes.Count(group, []byte{':'}) == size {
			_, codes, more = parameter(codes, true)
		}
	}
	var value Color
	for range size {
		n, codes, more = parameter(codes, true)
		value = value<<8 | Color(n&0xff) //nolint:mnd // One byte of the color.
	}
	*color |= value
	return codes, more
}

// parameter reads the first number of a color code, up to a semicolon, or up to a colon too. It returns -1 for what is
// no number, and whether more follow.
func parameter(codes []byte, colons bool) (int, []byte, bool) {
	end := 0
	for end < len(codes) && codes[end] != ';' && (codes[end] != ':' || !colons) {
		end++
	}
	n := -1
	if end <= len("255") {
		n = number(codes[:end])
	}
	if end == len(codes) {
		return n, nil, false
	}
	return n, codes[end+1:], true
}

// color turns the places in the text that was read into places in the line. It splits the spans where the style
// changes, and adds a span for each escape sequence. Every text of the record is then in Own.
func (s *Scanner) color() {
	r := s.r
	for i := range r.Fields {
		f := &r.Fields[i]
		f.At, f.Value.Owned = s.inLine(f.At), true
	}
	r.Message.Owned = true

	s.spans = append(s.spans[:0], r.Spans...)
	r.Spans = r.Spans[:0]
	next := 0
	for i, run := range s.runs {
		end := r.clean
		if i > 0 {
			before := s.runs[i-1]
			s.add(Span{Range{before.line + run.text - before.text, run.line}, KindEscape, 0})
		}
		if i+1 < len(s.runs) {
			end = s.runs[i+1].text
		}
		for at := run.text; at < end; {
			for next < len(s.spans) && s.spans[next].End <= at {
				next++
			}
			stop, kind := end, KindNone
			if next < len(s.spans) {
				if s.spans[next].Start > at {
					stop = min(end, s.spans[next].Start)
				} else {
					stop, kind = min(end, s.spans[next].End), s.spans[next].Kind
				}
			}
			s.add(Span{Range{run.line + at - run.text, run.line + stop - run.text}, kind, run.style})
			at = stop
		}
	}
}

func (s *Scanner) add(span Span) {
	spans := s.r.Spans
	if n := len(spans); n > 0 && spans[n-1] == (Span{Range{spans[n-1].Start, span.Start}, span.Kind, span.Style}) {
		spans[n-1].End = span.End
	} else if span.Kind != KindNone || span.Style != 0 {
		s.r.Spans = append(s.r.Spans, span)
	}
}

// inLine returns where a place in the text that was read stands in the line.
func (s *Scanner) inLine(at Range) Range {
	if at.Start == at.End {
		start := s.place(at.Start)
		return Range{start, start}
	}
	return Range{s.place(at.Start), s.place(at.End-1) + 1}
}

func (s *Scanner) place(at uint32) uint32 {
	low, high := 0, len(s.runs)
	for high-low > 1 {
		mid := (low + high) / 2 //nolint:mnd // The middle.
		if s.runs[mid].text <= at {
			low = mid
		} else {
			high = mid
		}
	}
	return s.runs[low].line + at - s.runs[low].text
}

// firstOdd returns the index of a byte near the first one that is not printable ASCII or a tab, and the length of the
// line when there is none. It looks at eight bytes at a time.
func firstOdd(line []byte) int {
	const (
		ones  = 0x0101010101010101
		highs = 0x8080808080808080
		dels  = unicode.MaxASCII * ones
		size  = 8
	)
	i := 0
	for ; i+size <= len(line); i += size {
		w := binary.LittleEndian.Uint64(line[i:])
		// The high bit of each byte that is below a space, and of each that is a DEL. One after such a byte may be set too.
		control := (w-' '*ones)&^w | ((w^dels)-ones)&^(w^dels)
		if (w|control)&highs == 0 {
			continue
		}
		if w&highs != 0 {
			return i
		}
		for _, c := range line[i : i+size] {
			if isControl(c) {
				return i
			}
		}
	}
	for ; i < len(line); i++ {
		if c := line[i]; isControl(c) || c >= utf8.RuneSelf {
			return i
		}
	}
	return len(line)
}

// isControl reports whether c is a control character other than a tab.
func isControl(c byte) bool { return c < ' ' && c != '\t' || c == unicode.MaxASCII }

// hidden reports whether the line holds a character that a person cannot see, or bytes that are not UTF-8. An escape
// sequence is none of them.
func hidden(line []byte) bool {
	for i := 0; i < len(line); {
		if c := line[i]; c < utf8.RuneSelf {
			if c == esc {
				i = escapeEnd(line, i)
				continue
			}
			if isControl(c) {
				return true
			}
			i++
			continue
		}
		r, size := utf8.DecodeRune(line[i:])
		if r == utf8.RuneError && size == 1 {
			return true
		}
		// IsPrint is quick, and says no for more than what is hidden.
		if !strconv.IsPrint(r) && unicode.In(r, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp) {
			return true
		}
		i += size
	}
	return false
}
