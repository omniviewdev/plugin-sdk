package scan

import (
	"bytes"

	"github.com/omniviewdev/plugin-sdk/pkg/severity"
)

const (
	// maxAccessHead is how far into the line the time of an access log may begin.
	maxAccessHead = 256
	accessTime    = len("02/Jan/2006:15:04:05")
	statusLen     = len("200")
)

// access reads the common and the combined access log, which Apache, nginx, Traefik and many others write:
//
//	host ident user [02/Jan/2006:15:04:05 -0700] "GET /path HTTP/1.1" 200 1234 "referer" "agent"
//
// What a server adds at the end is read as free text, except for how long the request took. The line states no level,
// so it is derived from the status.
func (s *Scanner) access() FormatID {
	b := s.text
	open := bytes.IndexByte(b[:min(len(b), maxAccessHead)], '[')
	if open < 1 || len(b) < open+1+accessTime || b[open+3] != '/' {
		return ""
	}
	at, end, ok := s.timeAt(b, open+1)
	if !ok || at.micros == 0 || !bytes.HasPrefix(b[end:], []byte(`] "`)) {
		return ""
	}
	request := end + len(`] "`)
	after, escaped, ok := s.stringEnd(request)
	status := after + len(`" `)
	if !ok || s.at(after+1) != ' ' || len(b) < status+statusLen || !isStatus(b[status:]) {
		return ""
	}
	s.setTime(at)
	s.accessHead(open)
	s.mark(open, end+1, KindTime)
	s.request(request, after, escaped)
	s.r.Message, s.told = s.ownText(request, after, escaped), roleMessage
	s.mark(status, status+statusLen, s.field([]byte("status"), status, status+statusLen, KindNumber))
	s.r.Flags |= FlagLevelDerived
	switch b[status] {
	case '5':
		s.r.Level = severity.Error
	case '4':
		s.r.Level = severity.Warning
	default:
		s.r.Level = severity.Info
	}
	s.accessTail(status + statusLen)
	return Access
}

// isStatus reports whether b begins with the three digits of an HTTP status and then ends or goes on with a space.
func isStatus(b []byte) bool {
	return b[0] >= '1' && b[0] <= '5' && number(b[:statusLen]) >= 0 && (len(b) == statusLen || b[statusLen] == ' ')
}

// accessHead reads who asked: the address and the name of the user. A dash stands for nothing.
func (s *Scanner) accessHead(end int) {
	b := s.text
	host := max(bytes.IndexByte(b[:end], ' '), 0)
	kind := s.kindOf(b[:host])
	s.mark(0, host, s.field([]byte("client"), 0, host, kind))
	last := end
	for last > host && b[last-1] == ' ' {
		last--
	}
	start := last
	for start > host+1 && b[start-1] != ' ' {
		start--
	}
	if start < last && string(b[start:last]) != "-" {
		s.mark(start, last, s.field([]byte("user"), start, last, KindText))
	}
}

// request reads a request line. What a client sent instead of one stays text.
func (s *Scanner) request(start, end int, escaped bool) {
	b := s.text[start:end]
	method := bytes.IndexByte(b, ' ')
	version := bytes.LastIndex(b, []byte(" HTTP/"))
	if method < 1 || version < method {
		s.mark(start, end, KindText)
		return
	}
	method += start
	s.mark(start, method, s.field([]byte("method"), start, method, KindMethod))
	path := min(method+1, start+version)
	version += start
	value := s.ownText(path, version, escaped)
	s.mark(path, version, s.fieldOf([]byte("path"), span(path, version), value, KindPath))
	s.mark(version+1, end, s.field([]byte("protocol"), version+1, end, KindText))
}

// accessTail reads what follows the status: the size of the answer, where the client came from, the client, and what
// the server adds.
func (s *Scanner) accessTail(i int) {
	if end := s.tokenEnd(i + 1); end > i+1 {
		if _, kind := Number(s.text[i+1 : end]); kind == KindNumber {
			s.mark(i+1, end, s.field([]byte("bytes"), i+1, end, kind))
			i = end
		} else if s.text[i+1] == '-' {
			i = end
		}
	}
	for _, name := range [...]string{"referer", "agent"} {
		if s.at(i+1) != '"' {
			break
		}
		start := i + len(` "`)
		end, escaped, ok := s.stringEnd(start)
		if !ok {
			break
		}
		if string(s.text[start:end]) != "-" {
			s.quoted([]byte(name), start, end, escaped)
		}
		s.mark(i+1, end+1, KindText)
		i = end + 1
	}
	// nginx and others write seconds with a fraction right here, and Traefik ends the line with a duration.
	if end := s.tokenEnd(i + 1); end > i+1 {
		took := s.text[i+1 : end]
		if _, kind := Number(took); kind == KindNumber && bytes.IndexByte(took, '.') > 0 {
			from := len(s.r.Own)
			s.r.Own = append(append(s.r.Own, took...), 's')
			value := Text{Range: span(from, len(s.r.Own)), Owned: true}
			s.mark(i+1, end, s.fieldOf([]byte("duration"), span(i+1, end), value, KindDuration))
			i = end
		}
	}
	s.words(i)
	last := len(s.text)
	start := last
	for start > i && !isSpace(s.text[start-1]) {
		start--
	}
	if _, kind := Number(s.text[start:last]); kind == KindDuration {
		s.field([]byte("duration"), start, last, kind)
	}
}

// tokenEnd returns the index of the space that ends what begins at i, or the end of the text.
func (s *Scanner) tokenEnd(i int) int {
	for i < len(s.text) && !isSpace(s.text[i]) {
		i++
	}
	return i
}
