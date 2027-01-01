package scan_test

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/omniviewdev/plugin-sdk/pkg/text/scan"
)

func TestNumber(t *testing.T) {
	for text, want := range map[string]struct {
		value float64
		kind  scan.Kind
	}{
		"0":                                  {0, scan.KindNumber},
		"502":                                {502, scan.KindNumber},
		"-3.25":                              {-3.25, scan.KindNumber},
		"+7":                                 {7, scan.KindNumber},
		".5":                                 {0.5, scan.KindNumber},
		"1e3":                                {1000, scan.KindNumber},
		"1.5E-3":                             {0.0015, scan.KindNumber},
		"250ms":                              {0.25, scan.KindDuration},
		"1m30.5s":                            {90.5, scan.KindDuration},
		"-1h30m":                             {-5400, scan.KindDuration},
		"20µs":                               {0.00002, scan.KindDuration},
		"2d":                                 {172800, scan.KindDuration},
		"512B":                               {512, scan.KindSize},
		"1.5KB":                              {1500, scan.KindSize},
		"64MiB":                              {64 << 20, scan.KindSize},
		"2Gi":                                {2 << 30, scan.KindSize},
		"":                                   {},
		"-":                                  {},
		"1.":                                 {},
		"1.2.3":                              {},
		"12 ms":                              {},
		"5x":                                 {},
		"1m-3s":                              {},
		"1e":                                 {},
		"ms":                                 {},
		"NaN":                                {},
		"0x1f":                               {},
		"1h30":                               {},
		"1,532":                              {},
		"1ms2":                               {},
		"1MBs":                               {},
		"1234567890123456789012345678901234": {},
	} {
		value, kind := scan.Number([]byte(text))
		require.Equal(t, want.kind, kind, text)
		require.InDelta(t, want.value, value, 1e-12, text)
	}
}

func TestTheKindOfAValue(t *testing.T) {
	for value, want := range map[string]scan.Kind{
		"text": scan.KindText, "true": scan.KindBool, "false": scan.KindBool, "null": scan.KindNull, "truest": scan.KindText,
		"12": scan.KindNumber, "12ms": scan.KindDuration, "12MB": scan.KindSize,
		"2027-01-01": scan.KindTime, "2027-01-01T17:19:02Z": scan.KindTime, "17:19:02.5": scan.KindTime,
		"10.0.0.1": scan.KindAddress, "10.0.0.1:8080": scan.KindAddress, "10.0.0.0/16": scan.KindAddress,
		"::1": scan.KindAddress, "fe80::1": scan.KindAddress, "2001:db8:0:0:0:0:0:1": scan.KindAddress,
		"1.2.3": scan.KindText, "1.2.3.4.5": scan.KindText, "10.0.0.1:": scan.KindText, "1234.1.1.1": scan.KindText,
		"a::b::zz": scan.KindText, "ab:cd": scan.KindText, "::": scan.KindText, "10.0.0.1/": scan.KindText,
		"4bf92f3577b34da6":                     scan.KindID,
		"f47ac10b-58cc-4372-a567-0e02b2c3d479": scan.KindID,
		"abcdefabcdefabcd":                     scan.KindText,
		"deadbeef":                             scan.KindText,
		"https://example.com/a?b=c":            scan.KindURL, "postgres://db/shop": scan.KindURL, "https://": scan.KindText,
		"/api/v1/pods": scan.KindPath, "/": scan.KindText, "//a": scan.KindText,
	} {
		_, got := field(t, "a=1 key="+value, "key")
		require.Equal(t, want, got, value)
	}
}

func TestTheTimeOfALine(t *testing.T) {
	const at = "2027-01-01T17:19:02Z"
	for line, want := range map[string]struct {
		time    string
		assumed bool
	}{
		"2027-01-01T17:19:02Z x":                 {at, false},
		"2027-01-01T17:19:02.5Z x":               {"2027-01-01T17:19:02.5Z", false},
		"2027-01-01T17:19:02.123456789Z x":       {"2027-01-01T17:19:02.123456Z", false},
		"2027-01-01 19:19:02+02:00 x":            {at, false},
		"2027-01-01 12:49:02 -0430 x":            {at, false},
		"2027-01-01 17:19:02 +0000 UTC m=+0.1 x": {at, false},
		"2027/01/01 17:19:02 UTC x":              {at, false},
		"2027/01/01 17:19:02 x":                  {at, true},
		"01/Jan/2027:17:19:02 +0000 x":           {at, false},
		"1:M 01 Jan 2027 17:19:02 * x":           {at, true},
		"Jan  1 17:19:02 node x":                 {at, true},
		"Dec 31 17:19:02 node x":                 {"2026-12-31T17:19:02Z", true},
		"INFO [2027-01-01 17:19:02] x":           {at, true},
		"ts=1767287942 a=1":                      {"2026-01-01T17:19:02Z", false},
		"ts=1767287942.25 a=1":                   {"2026-01-01T17:19:02.25Z", false},
		"ts=1767287942250 a=1":                   {"2026-01-01T17:19:02.25Z", false},
		"ts=1767287942250000 a=1":                {"2026-01-01T17:19:02.25Z", false},
		"ts=1767287942250000000 a=1":             {"2026-01-01T17:19:02.25Z", false},
		"backup of 2027-01-01T17:19:02Z is done": {"", false},
		"2027-01-01 is a day":                    {"", false},
		"17:19:02 x":                             {"", false},
		"2027-13-01T17:19:02Z x":                 {"", false},
		"2027-02-30T17:19:02Z x":                 {"", false},
		"2027-01-01T25:19:02Z x":                 {"", false},
		"time=35 took=3":                         {"", false},
		"time=12ms took=3":                       {"", false},
	} {
		r, _ := read(line)
		got := ""
		if r.Time != 0 {
			got = time.UnixMicro(r.Time).UTC().Format(time.RFC3339Nano)
		}
		require.Equal(t, want.time, got, line)
		require.Equal(t, want.assumed, r.Flags&scan.FlagZoneAssumed != 0, line)
	}
}

func TestATimeWithoutAYearNeedsAYear(t *testing.T) {
	r := new(scan.Record)
	scan.NewScanner(scan.NewKeys()).Scan([]byte("I0101 17:19:02.000000 1 a.go:1] x"), r)
	require.Zero(t, r.Time)
}
