package value

import (
	"strings"
	"time"
)

// ParseCivil accepts only the finite common domain. PostgreSQL's BC era,
// extended years and 24:00:00 cannot be represented in that domain.
// Time-zone input must be the exact output of a UTC session.
func ParseCivil(kind string, v any) (time.Time, error) {
	s, ok := v.(string)
	if !ok {
		return time.Time{}, ErrValue
	}
	layout := time.DateTime
	switch kind {
	case "date":
		layout = time.DateOnly
	case "time":
		layout = time.TimeOnly
	case "timestamptz":
		s, ok = strings.CutSuffix(s, "+00")
		if !ok {
			return time.Time{}, ErrValue
		}
	case "timestamp":
	default:
		return time.Time{}, ErrValue
	}
	t, err := time.Parse(layout, s)
	if err != nil || kind != "time" && t.Year() < 1 || t.Nanosecond()%1000 != 0 {
		return time.Time{}, ErrValue
	}
	return t, nil
}

// CivilText preserves the wall clock and never converts local timestamps
// through a client time zone. Only a timestamptz denotes an instant.
func CivilText(kind string, t time.Time) (string, error) {
	if t.Nanosecond()%1000 != 0 {
		return "", ErrValue
	}
	switch kind {
	case "time":
		return t.Format(time.TimeOnly + ".999999"), nil
	case "date":
		return t.Format(time.DateOnly), nil
	case "timestamp":
		return t.Format(time.DateTime + ".999999"), nil
	case "timestamptz":
		_, offset := t.Zone()
		if offset == 0 {
			return t.Format(time.DateTime+".999999") + "+00", nil
		}
	}
	return "", ErrValue
}
