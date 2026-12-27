package view

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// maxDurationBytes is the most bytes of a text that is read as a length of time.
const maxDurationBytes = 64

// The seconds of a unit of an ISO 8601 duration.
const (
	secondsOfMinute = 60
	secondsOfHour   = 60 * secondsOfMinute
	secondsOfDay    = 24 * secondsOfHour
	secondsOfWeek   = 7 * secondsOfDay
)

// ParseDuration reads a length of time into seconds: as Go and Kubernetes write one, such as 30s, 1m, 720h or 1h30m,
// where m is a minute, or as ISO 8601 does without years and months, whose lengths are not fixed, such as PT1M or
// P1DT12H. It reports false for any other text.
//
// testdata/durations.json holds cases that another implementation is held to as well.
func ParseDuration(text string) (float64, bool) {
	if len(text) > maxDurationBytes {
		return 0, false
	}
	if rest, iso := strings.CutPrefix(text, "P"); iso {
		return parseISODuration(rest)
	}
	length, err := time.ParseDuration(text)
	return length.Seconds(), err == nil
}

// parseISODuration reads what follows the P of an ISO 8601 duration.
func parseISODuration(text string) (float64, bool) {
	date, clock, timed := strings.Cut(text, "T")
	days, inDate, ok := isoParts(date, "WD", []float64{secondsOfWeek, secondsOfDay})
	if !ok {
		return 0, false
	}
	hours, inClock, ok := isoParts(clock, "HMS", []float64{secondsOfHour, secondsOfMinute, 1})
	// A T is followed by a part of the time, and a duration has a part at all.
	if !ok || timed && inClock == 0 || inDate+inClock == 0 {
		return 0, false
	}
	total := days + hours
	return total, !math.IsInf(total, 0)
}

// isoParts reads numbers that each end with a letter of units, in the order of units, and gives their seconds and how
// many there are. Only seconds have a fraction.
func isoParts(text, units string, seconds []float64) (float64, int, bool) {
	total, parts := 0.0, 0
	for text != "" {
		end := pastDigits(text, 0)
		whole := end
		if end < len(text) && text[end] == '.' {
			end = pastDigits(text, end+1)
		}
		if whole == 0 || end == len(text) {
			return 0, 0, false
		}
		at := strings.IndexByte(units, text[end])
		if at < 0 || end > whole && (units[at] != 'S' || end == whole+1) {
			return 0, 0, false
		}
		number, err := strconv.ParseFloat(text[:end], 64)
		if err != nil {
			return 0, 0, false
		}
		total += number * seconds[at]
		parts++
		text, units, seconds = text[end+1:], units[at+1:], seconds[at+1:]
	}
	return total, parts, true
}
