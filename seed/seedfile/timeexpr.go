package seedfile

import (
	"strconv"
	"strings"
	"time"
)

// timeExpr is an instant: the run's (!now), a fixed one (!date), or the run's moved by a
// duration (!ago, !in). Its encoding follows the column: Unix seconds for a numeric column, the
// date for a date column, else RFC 3339 text Postgres casts to timestamps.
type timeExpr struct {
	fixed  time.Time
	offset time.Duration
	isDate bool
	run    bool
}

func (e *timeExpr) appendJSON(b []byte, ev *eval) ([]byte, error) {
	t := e.fixed
	if e.run {
		t = ev.now.Add(e.offset)
	}
	switch {
	case ev.column != nil && ev.column.numeric:
		return strconv.AppendInt(b, t.Unix(), 10), nil
	case ev.column != nil && ev.column.date, e.isDate:
		return appendString(b, t.UTC().Format(time.DateOnly)), nil
	}
	return appendString(b, t.UTC().Format(time.RFC3339Nano)), nil
}

// parseDate reads !date's argument: RFC 3339 or YYYY-MM-DD (midnight UTC).
func parseDate(s string) (*timeExpr, bool) {
	if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
		return &timeExpr{fixed: t}, true
	}
	if t, err := time.Parse(time.DateOnly, s); err == nil {
		return &timeExpr{fixed: t, isDate: true}, true
	}
	return nil, false
}

// parseDuration reads a Go duration that may also use d (24h) and w (7d): 7d, 1w2d, 36h30m.
// Signs are refused: !ago and !in say the direction.
func parseDuration(s string) (time.Duration, bool) {
	if s == "" || strings.ContainsAny(s, "+-") {
		return 0, false
	}
	var total time.Duration
	for s != "" {
		i := strings.IndexFunc(s, func(r rune) bool { return (r < '0' || r > '9') && r != '.' })
		if i <= 0 {
			return 0, false
		}
		j := i + strings.IndexFunc(s[i:], func(r rune) bool { return r >= '0' && r <= '9' || r == '.' })
		if j < i {
			j = len(s)
		}
		num, unit := s[:i], s[i:j]
		var d time.Duration
		switch unit {
		case "d", "w":
			n, err := strconv.ParseFloat(num, 64)
			if err != nil {
				return 0, false
			}
			days := n
			if unit == "w" {
				days *= 7
			}
			d = time.Duration(days * float64(24*time.Hour))
		default:
			var err error
			if d, err = time.ParseDuration(num + unit); err != nil {
				return 0, false
			}
		}
		total += d
		s = s[j:]
	}
	return total, true
}
