package view

import (
	"regexp"
	"time"
)

// timeForm is an RFC 3339 time as a page reads one: a capital T and Z, two digits for each part of the time, no leap
// second, a fraction after a point, and an offset of less than a day. time.Parse alone takes more, such as a comma
// before the fraction, an hour of one digit and an offset of 24 hours.
var timeForm = regexp.MustCompile(
	`^\d{4}-\d\d-\d\dT([01]\d|2[0-3]):[0-5]\d:[0-5]\d(\.\d+)?(Z|[+-]([01]\d|2[0-3]):[0-5]\d)$`)

// ParseTime reads an RFC 3339 time, such as 2026-11-17T02:08:43Z or 2026-11-17T03:08:43.5+01:00. It reports false for
// any other text and for a day that its month does not have.
//
// testdata/times.json holds cases that another implementation is held to as well.
func ParseTime(text string) (time.Time, bool) {
	if !timeForm.MatchString(text) {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, text)
	return at, err == nil
}
