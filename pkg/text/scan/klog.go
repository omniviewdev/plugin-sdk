package scan

import (
	"bytes"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

// klogHeader is the header of klog up to the end of the time without its fraction. The first letter is the level.
const klogHeader = len("I0102 15:04:05")

// klog reads the lines of klog and glog:
//
//	I0102 15:04:05.000000       1 file.go:12] message
//	I0102 15:04:05.000000       1 file.go:12] "message" key="value"
//
// The header names the day and no year.
func (s *Scanner) klog() FormatID {
	b := s.text
	if len(b) < klogHeader || b[5] != ' ' {
		return ""
	}
	var level severity.Severity
	switch b[0] {
	case 'I':
		level = severity.Info
	case 'W':
		level = severity.Warning
	case 'E':
		level = severity.Error
	case 'F':
		level = severity.Fatal
	default:
		return ""
	}
	month, dayOf := digits(b[1], b[2]), digits(b[3], b[4])
	micros, n := clock(b[6:])
	if n == 0 || dayOf < 1 || dayOf > daysIn(leapYear, month) {
		return ""
	}
	n += 6
	s.r.Level = level
	s.mark(0, 1, KindLevel)
	s.mark(1, n, KindTime)
	s.setTime(s.nearest(month, dayOf, micros))

	start := s.klogCaller(n)
	s.r.Message, s.told = Text{Range: span(start, len(b)), Owned: false}, roleMessage
	if s.at(start) == '"' {
		if end, escaped, ok := s.stringEnd(start + 1); ok {
			s.r.Message = s.ownText(start+1, end, escaped)
			s.mark(start, end+1, KindMessage)
			start = end + 1
		}
	}
	s.words(start)
	return Klog
}

// klogCaller reads the thread and the place in the code that follow the time. It returns where the message begins.
func (s *Scanner) klogCaller(i int) int {
	b := s.text
	thread := s.space(i)
	end := thread
	for isDigit(s.at(end)) {
		end++
	}
	start := s.space(end)
	n := bytes.IndexByte(b[start:], ']')
	if n <= 0 || bytes.IndexByte(b[start:start+n], ' ') >= 0 {
		return thread
	}
	s.mark(thread, end, KindNumber)
	s.mark(start, start+n, s.field([]byte("caller"), start, start+n, KindPath))
	s.mark(start+n, start+n+1, KindPunct)
	return s.space(start + n + 1)
}
