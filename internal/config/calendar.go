package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

func ShiftTime(t time.Time, expression string) (time.Time, error) {
	if !strings.HasPrefix(expression, "now") {
		return t, fmt.Errorf("invalid time shift %s", expression)
	}
	s := strings.TrimPrefix(expression, "now")
	for len(s) > 0 {
		op := s[0]
		s = s[1:]
		if op == '/' {
			if len(s) == 0 {
				return t, fmt.Errorf("missing time shift boundary")
			}
			unit := s[0]
			s = s[1:]
			y, m, d := t.Date()
			switch unit {
			case 's':
				t = t.Truncate(time.Second)
			case 'm':
				t = t.Truncate(time.Minute)
			case 'h':
				t = time.Date(y, m, d, t.Hour(), 0, 0, 0, t.Location())
			case 'd':
				t = time.Date(y, m, d, 0, 0, 0, 0, t.Location())
			case 'w':
				t = time.Date(y, m, d, 0, 0, 0, 0, t.Location()).AddDate(0, 0, -(int(t.Weekday())+6)%7)
			case 'M':
				t = time.Date(y, m, 1, 0, 0, 0, 0, t.Location())
			case 'y':
				t = time.Date(y, 1, 1, 0, 0, 0, 0, t.Location())
			default:
				return t, fmt.Errorf("invalid time shift boundary")
			}
			continue
		}
		if op != '+' && op != '-' {
			return t, fmt.Errorf("invalid time shift operator")
		}
		i := 0
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		if i == 0 || i == len(s) {
			return t, fmt.Errorf("invalid time shift offset")
		}
		n, err := strconv.Atoi(s[:i])
		if err != nil || n > 1000000 {
			return t, fmt.Errorf("time shift offset out of range")
		}
		if op == '-' {
			n = -n
		}
		unit := s[i]
		s = s[i+1:]
		switch unit {
		case 's':
			t = t.Add(time.Duration(n) * time.Second)
		case 'm':
			t = t.Add(time.Duration(n) * time.Minute)
		case 'h':
			t = t.Add(time.Duration(n) * time.Hour)
		case 'd':
			t = t.AddDate(0, 0, n)
		case 'w':
			t = t.AddDate(0, 0, 7*n)
		case 'M':
			t = shiftCalendarMonths(t, n)
		case 'y':
			t = shiftCalendarMonths(t, 12*n)
		default:
			return t, fmt.Errorf("invalid time shift unit")
		}
	}
	if t.Unix() < 0 || t.Unix() > 9223372035 {
		return t, fmt.Errorf("time shift exceeds history clock range")
	}
	return t, nil
}

func shiftCalendarMonths(t time.Time, months int) time.Time {
	first := time.Date(t.Year(), t.Month()+time.Month(months), 1, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
	day := t.Day()
	last := time.Date(first.Year(), first.Month()+1, 0, 0, 0, 0, 0, t.Location()).Day()
	if day > last {
		day = last
	}
	return time.Date(first.Year(), first.Month(), day, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
}
