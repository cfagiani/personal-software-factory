package v1

import (
	"fmt"
	"time"
)

// timestampLayouts are the accepted UTC timestamp formats.
var timestampLayouts = []string{time.RFC3339, "2006-01-02"}

// ParseTimestamp parses a UTC timestamp in one of the accepted factory
// formats (RFC 3339 or a bare calendar date).
func ParseTimestamp(s string) (time.Time, error) {
	for _, layout := range timestampLayouts {
		if t, err := time.Parse(layout, s); err == nil {
			return t.UTC(), nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid timestamp %q; want RFC 3339 or YYYY-MM-DD", s)
}

// FormatUTC renders t as an RFC 3339 UTC timestamp.
func FormatUTC(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

// NowUTC returns the current time as an RFC 3339 UTC timestamp.
func NowUTC() string {
	return FormatUTC(time.Now())
}
