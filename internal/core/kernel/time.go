package kernel

import (
	"fmt"
	"math"
	"time"
)

func divEuclid(a, b int64) int64 {
	q := a / b
	r := a % b
	if r < 0 {
		q--
	}
	return q
}

func remEuclid(a, b int64) int64 {
	r := a % b
	if r < 0 {
		r += b
	}
	return r
}

// CivilFromDays converts days since the Unix epoch (1970-01-01) into proleptic
// Gregorian (year, month, day) using Howard Hinnant's civil_from_days algorithm.
func CivilFromDays(days int64) (year int64, month, day uint32) {
	const maxSafe = math.MaxInt64 - 719468
	var z int64
	if days > maxSafe {
		z = math.MaxInt64
	} else {
		z = days + 719468
	}
	era := divEuclid(z, 146097)
	doe := remEuclid(z, 146097)
	yoe := (doe - doe/1460 + doe/36524 - doe/146096) / 365
	doy := doe - (365*yoe + yoe/4 - yoe/100)
	mp := (5*doy + 2) / 153
	d := doy - (153*mp+2)/5 + 1
	var m int64
	if mp < 10 {
		m = mp + 3
	} else {
		m = mp - 9
	}
	y := yoe + era*400
	if m <= 2 {
		y++
	}
	if m < 1 || m > 12 || d < 1 || d > 31 {
		return y, 0, 0
	}
	return y, uint32(m), uint32(d)
}

// FormatUTCDate formats secs since the Unix epoch as YYYY-MM-DD (UTC).
func FormatUTCDate(secs uint64) string {
	d := secs / 86400
	var days int64
	if d > math.MaxInt64/2 {
		days = math.MaxInt64 / 2
	} else {
		days = int64(d)
	}
	y, m, day := CivilFromDays(days)
	return fmt.Sprintf("%04d-%02d-%02d", y, m, day)
}

// FormatUTCMillis formats a non-negative duration since the Unix epoch as
// RFC 3339 / ISO-8601 UTC with milliseconds: YYYY-MM-DDTHH:MM:SS.sssZ.
func FormatUTCMillis(dur time.Duration) string {
	if dur < 0 {
		dur = 0
	}
	totalSecs := uint64(dur / time.Second)
	millis := uint64((dur % time.Second) / time.Millisecond)
	return FormatUTCSecsMillis(totalSecs, millis)
}

// FormatUTCSecsMillis formats Unix seconds and subsecond milliseconds (0..999)
// as YYYY-MM-DDTHH:MM:SS.sssZ.
func FormatUTCSecsMillis(totalSecs, millis uint64) string {
	d := totalSecs / 86400
	var days int64
	if d > math.MaxInt64/2 {
		days = math.MaxInt64 / 2
	} else {
		days = int64(d)
	}
	rem := totalSecs % 86400
	hour := rem / 3600
	minute := (rem % 3600) / 60
	sec := rem % 60
	year, month, day := CivilFromDays(days)
	return fmt.Sprintf("%04d-%02d-%02dT%02d:%02d:%02d.%03dZ", year, month, day, hour, minute, sec, millis)
}
