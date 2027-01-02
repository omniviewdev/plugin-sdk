package scan

import (
	"math"
	"strconv"
	"time"
)

const (
	second = int64(time.Second / time.Microsecond)
	minute = 60 * second
	hour   = 60 * minute
	day    = hoursOfDay * hour

	hoursOfDay = 24

	dateLen  = len("2006-01-02")
	clockLen = len("15:04:05")
	monthLen = len("Jan")
	// leapYear is a year that has every day.
	leapYear = 2000

	decimal = 10
)

// instant is a time that a line states. micros is 0 when the text states a part of a time only, such as a date. zoned
// says that it names its zone.
type instant struct {
	micros int64
	zoned  bool
}

// instant reads a value that is a time from its first to its last byte: a date and a time, or the seconds,
// milliseconds, microseconds or nanoseconds since the Unix epoch.
func (s *Scanner) instant(b []byte) (instant, bool) {
	if t, ok := epoch(b); ok {
		return t, true
	}
	t, end, ok := s.timeAt(b, 0)
	return t, ok && end == len(b)
}

// timeAt reads the time that begins at b[i] and returns the index after it. It knows these ways to write one:
//
//	2006-01-02T15:04:05.000Z07:00   also with a space or slashes, with a comma, without a zone, and the date alone
//	02/Jan/2006:15:04:05 -0700      access logs
//	02 Jan 2006 15:04:05.000        Redis
//	Jan _2 15:04:05                 syslog, which leaves out the year
//	15:04:05.000                    the time of a day, which is no instant
func (s *Scanner) timeAt(b []byte, i int) (instant, int, bool) {
	b = b[i:]
	var t instant
	var n int
	switch {
	case len(b) >= clockLen && b[2] == ':':
		_, n = clock(b)
	case len(b) >= dateLen && b[4] == b[7] && (b[4] == '-' || b[4] == '/'):
		t, n = dated(b, number(b[:4]), number(b[5:7]), number(b[8:10]), dateLen)
	case len(b) > dateLen && b[2] == b[6] && (b[2] == '/' || b[2] == ' '):
		t, n = dated(b, number(b[7:11]), month(b[3:]), number(b[:2]), dateLen+1)
	case len(b) > monthLen+clockLen+2 && b[3] == ' ' && isLetter(b[0]):
		t, n = s.yearless(b)
	}
	return t, i + n, n > 0
}

// dated reads the clock and the zone that follow a date of n bytes. It returns the length of it all, and 0 when the
// numbers make no date.
func dated(b []byte, year, month, dayOf, n int) (instant, int) {
	if year < 0 || month < 1 || dayOf < 1 || dayOf > daysIn(year, month) {
		return instant{}, 0
	}
	if n+clockLen >= len(b) || b[n] != 'T' && b[n] != ' ' && b[n] != ':' && b[n] != 't' {
		if n < len(b) && isWordByte(b[n]) {
			n = 0
		}
		return instant{}, n
	}
	micros, length := clock(b[n+1:])
	if length == 0 {
		return instant{}, n
	}
	n += 1 + length
	offset, length, zoned := zone(b[n:])
	return instant{micros: date(year, month, dayOf) + micros - offset, zoned: zoned}, n + length
}

// yearless reads a date such as "Jan  2 15:04:05" and takes the year that brings it closest to s.Near.
func (s *Scanner) yearless(b []byte) (instant, int) {
	n := monthLen + len(" _2")
	tens := b[4]
	if tens == ' ' {
		tens = '0'
	}
	m, d := month(b), digits(tens, b[5])
	if m == 0 || d < 1 || d > daysIn(leapYear, m) || b[n] != ' ' {
		return instant{}, 0
	}
	micros, length := clock(b[n+1:])
	if length == 0 {
		return instant{}, 0
	}
	return s.nearest(m, d, micros), n + 1 + length
}

// nearest returns the time of a date without a year, in the year that brings it closest to s.Near. The last day of
// February may be in none of the years around it.
func (s *Scanner) nearest(month, dayOf int, micros int64) instant {
	t := instant{}
	if s.Near == 0 {
		return t
	}
	const surely = 182 * day // no other year comes closer than that
	year, distance := time.UnixMicro(s.Near).UTC().Year(), int64(math.MaxInt64)
	for _, y := range [...]int{year, year - 1, year + 1} {
		if distance <= surely {
			break
		}
		if dayOf > daysIn(y, month) {
			continue
		}
		at := date(y, month, dayOf) + micros
		if d := max(at-s.Near, s.Near-at); d < distance {
			t.micros, distance = at, d
		}
	}
	return t
}

// clock reads hh:mm:ss with an optional fraction. It returns its length, 0 when b does not begin with one.
func clock(b []byte) (int64, int) {
	if len(b) < clockLen || b[2] != ':' || b[5] != ':' {
		return 0, 0
	}
	h, m, sec := number(b[:2]), number(b[3:5]), number(b[6:8])
	if h < 0 || h > 23 || m < 0 || m > 59 || sec < 0 || sec > 60 {
		return 0, 0
	}
	micros := int64(h)*hour + int64(m)*minute + int64(sec)*second
	n := clockLen
	if n+1 < len(b) && (b[n] == '.' || b[n] == ',') && isDigit(b[n+1]) {
		unit := second
		for n++; n < len(b) && isDigit(b[n]); n++ {
			unit /= decimal
			micros += int64(b[n]-'0') * unit
		}
	}
	if n < len(b) && isDigit(b[n]) {
		return 0, 0
	}
	return micros, n
}

// zone reads Z, UTC, GMT or an offset such as +02:00, with or without a space before it. It returns the offset in
// microseconds and the length.
func zone(b []byte) (int64, int, bool) {
	n := 0
	if len(b) > 1 && b[0] == ' ' {
		n = 1
	}
	rest := b[n:]
	word := func(w string) bool {
		return len(rest) >= len(w) && string(rest[:len(w)]) == w && (len(rest) == len(w) || !isWordByte(rest[len(w)]))
	}
	switch {
	case word("Z") || word("z"):
		return 0, n + 1, true
	case word("UTC") || word("GMT"):
		return 0, n + len("UTC"), true
	case len(rest) < len("+00") || rest[0] != '+' && rest[0] != '-':
		return 0, 0, false
	}
	h, m, end := digits(rest[1], rest[2]), 0, n+len("+00")
	switch tail := rest[len("+00"):]; {
	case len(tail) >= len(":00") && tail[0] == ':':
		m, end = digits(tail[1], tail[2]), end+len(":00")
	case len(tail) >= len("00") && digits(tail[0], tail[1]) >= 0:
		m, end = digits(tail[0], tail[1]), end+len("00")
	}
	if h < 0 || h > 23 || m < 0 || m > 59 || end < len(b) && isWordByte(b[end]) {
		return 0, 0, false
	}
	offset := int64(h)*hour + int64(m)*minute
	if rest[0] == '-' {
		offset = -offset
	}
	return offset, end, true
}

// epoch reads the time since the Unix epoch. Its unit shows in its size: a number of seconds has nine or ten digits
// from 1973 to 2286. A shorter number is no time.
func epoch(b []byte) (instant, bool) {
	n := 0
	for n < len(b) && isDigit(b[n]) {
		n++
	}
	if n < len(b) && (b[n] == 'e' || b[n] == 'E') || n == 1 && len(b) > maxNumber/2 {
		return epochFloat(b)
	}
	// A digit of the whole number counts this much, for each of the units.
	shift := 0
	switch n {
	case 9, 10: //nolint:mnd // The digits of seconds.
		shift = 6
	case 12, 13: //nolint:mnd // The digits of milliseconds.
		shift = 3
	case 15, 16: //nolint:mnd // The digits of microseconds.
	case 18, 19: //nolint:mnd // The digits of nanoseconds.
		shift = -3 //nolint:mnd // The last three do not count.
	default:
		return instant{}, false
	}
	var micros int64
	for _, c := range b[:n+min(shift, 0)] {
		micros = micros*decimal + int64(c-'0')
	}
	rest := b[n:]
	if len(rest) > 1 && rest[0] == '.' {
		rest = rest[1:]
	} else if len(rest) > 0 {
		return instant{}, false
	}
	for ; shift > 0; shift-- {
		digit := byte('0')
		if len(rest) > 0 {
			digit, rest = rest[0], rest[1:]
		}
		if !isDigit(digit) {
			return instant{}, false
		}
		micros = micros*decimal + int64(digit-'0')
	}
	for _, c := range rest {
		if !isDigit(c) {
			return instant{}, false
		}
	}
	return instant{micros: micros, zoned: true}, true
}

// epochFloat reads seconds that are written with an exponent, as 1.7672256e+09.
func epochFloat(b []byte) (instant, bool) {
	if len(b) > maxNumber {
		return instant{}, false
	}
	f, err := strconv.ParseFloat(string(b), 64)
	if err != nil || f < 1e8 || f >= 1e10 {
		return instant{}, false
	}
	return instant{micros: int64(f * float64(second)), zoned: true}, true
}

// date returns midnight of a day, UTC.
func date(year, month, dayOf int) int64 {
	return time.Date(year, time.Month(month), dayOf, 0, 0, 0, 0, time.UTC).UnixMicro()
}

// daysIn returns the days of a month, and 0 when there is no such month.
func daysIn(year, month int) int {
	days := [...]int{0, 31, 29, 31, 30, 31, 30, 31, 31, 30, 31, 30, 31}
	if month < 0 || month >= len(days) {
		return 0
	}
	if month == 2 && (year%4 != 0 || year%100 == 0 && year%400 != 0) {
		return days[month] - 1
	}
	return days[month]
}

// month reads the English short name of a month that b begins with, and returns 0 when it is none.
func month(b []byte) int {
	const names = "JanFebMarAprMayJunJulAugSepOctNovDec"
	for i := 0; i < len(names); i += monthLen {
		if string(b[:monthLen]) == names[i:i+monthLen] {
			return i/monthLen + 1
		}
	}
	return 0
}

// number reads a number of up to four digits, and returns -1 when b holds anything else.
func number(b []byte) int {
	n := 0
	for _, c := range b {
		if !isDigit(c) {
			return -1
		}
		n = n*decimal + int(c-'0')
	}
	return n
}

// digits returns the number that the two bytes write, or -1 when they are not digits.
func digits(a, b byte) int {
	if !isDigit(a) || !isDigit(b) {
		return -1
	}
	return int(a-'0')*decimal + int(b-'0')
}
