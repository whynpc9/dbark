//go:build dm8

package dm8

import (
	"time"

	"github.com/whynpc9/dbark/internal/value"
)

func layout(kind string) string {
	switch kind {
	case "date":
		return time.DateOnly
	case "time":
		return "15:04:05.000000"
	case "smalldatetime", "datetime", "datetime2":
		return "2006-01-02 15:04:05.0000000"
	case "datetimeoffset":
		return "2006-01-02 15:04:05.0000000 -07:00"
	}
	return ""
}

// All values have passed capture's declaration and target checks. Use
// explicit temporal text to avoid the driver's session-zone conversion.
func bindValue(kind string, v any) any {
	switch x := v.(type) {
	case time.Time:
		return x.Format(layout(kind))
	case bool:
		if x {
			return int64(1)
		}
		return int64(0)
	default:
		return v
	}
}

// The independent SQL reader uses fixed-width native formatting, including
// the original offset. Reject malformed text and implicit normalization.
func readValue(kind string, v any) (any, error) {
	if v == nil {
		return nil, nil
	}
	if kind == "bit" {
		n, ok := v.(int64)
		if !ok || n < 0 || n > 1 {
			return nil, value.ErrValue
		}
		return n == 1, nil
	}
	if format := layout(kind); format != "" {
		s, ok := v.(string)
		if !ok {
			return nil, value.ErrValue
		}
		t, err := time.Parse(format, s)
		if err != nil || t.Format(format) != s {
			return nil, value.ErrValue
		}
		return t, nil
	}
	return v, nil
}
