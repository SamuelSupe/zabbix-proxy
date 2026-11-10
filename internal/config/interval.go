package config

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Interval is compiled once per configuration; Next uses the caller's time zone.
type Interval struct {
	Base      int64
	flexible  []flexibleInterval
	schedules []calendarInterval
}
type flexibleInterval struct {
	delay                   int64
	first, last, start, end int
}
type calendarInterval struct{ filters [5][]bool }

func ParseInterval(value string) (*Interval, error) {
	if len(value) > 2048 {
		return nil, fmt.Errorf("interval exceeds 2048 bytes")
	}
	parts := strings.Split(value, ";")
	seconds := func(s string, maximum int64) (int64, error) {
		digits := s
		if len(digits) > 0 && strings.ContainsRune("smhdw", rune(digits[len(digits)-1])) {
			digits = digits[:len(digits)-1]
		}
		if digits == "" {
			return 0, fmt.Errorf("empty interval")
		}
		for _, c := range digits {
			if c < '0' || c > '9' {
				return 0, fmt.Errorf("invalid interval %q", s)
			}
		}
		d, err := Duration(s)
		if err != nil || d < 0 || d/time.Second > time.Duration(maximum) || d%time.Second != 0 {
			return 0, fmt.Errorf("interval must be whole seconds from 0 to %d: %q", maximum, s)
		}
		return int64(d / time.Second), nil
	}
	base, err := seconds(parts[0], 86400)
	if err != nil {
		return nil, err
	}
	out := &Interval{Base: base}
	for _, part := range parts[1:] {
		if part == "" {
			return nil, fmt.Errorf("empty custom interval")
		}
		if part[0] >= '0' && part[0] <= '9' {
			delay, period, ok := strings.Cut(part, "/")
			if !ok {
				return nil, fmt.Errorf("invalid flexible interval %q", part)
			}
			d, e := seconds(delay, 2147483647)
			if e != nil {
				return nil, e
			}
			day, hours, ok := strings.Cut(period, ",")
			if !ok {
				return nil, fmt.Errorf("invalid flexible period %q", period)
			}
			days := strings.Split(day, "-")
			if len(days) > 2 {
				return nil, fmt.Errorf("invalid weekdays")
			}
			first, e := strconv.Atoi(days[0])
			if e != nil || first < 1 || first > 7 {
				return nil, fmt.Errorf("invalid weekday")
			}
			last := first
			if len(days) == 2 {
				last, e = strconv.Atoi(days[1])
				if e != nil || last < first || last > 7 {
					return nil, fmt.Errorf("invalid weekday range")
				}
			}
			bounds := strings.Split(hours, "-")
			if len(bounds) != 2 {
				return nil, fmt.Errorf("invalid flexible hours")
			}
			clock := func(s string) (int, error) {
				p := strings.Split(s, ":")
				if len(p) != 2 || len(p[1]) != 2 {
					return 0, fmt.Errorf("invalid time %q", s)
				}
				h, e := strconv.Atoi(p[0])
				m, e2 := strconv.Atoi(p[1])
				if e != nil || e2 != nil || h < 0 || h > 24 || m < 0 || m > 59 || h == 24 && m != 0 {
					return 0, fmt.Errorf("invalid time %q", s)
				}
				return h*60 + m, nil
			}
			start, e := clock(bounds[0])
			if e != nil {
				return nil, e
			}
			end, e := clock(bounds[1])
			if e != nil || end <= start {
				return nil, fmt.Errorf("invalid flexible time range")
			}
			out.flexible = append(out.flexible, flexibleInterval{d, first, last, start, end})
		} else {
			var schedule calendarInterval
			names := []string{"md", "wd", "h", "m", "s"}
			mins := []int{1, 1, 0, 0, 0}
			maxs := []int{31, 7, 23, 59, 59}
			last := -1
			for part != "" {
				field := -1
				for i, name := range names {
					if strings.HasPrefix(part, name) {
						field = i
						part = part[len(name):]
						break
					}
				}
				if field < 0 || field <= last {
					return nil, fmt.Errorf("invalid scheduling field order")
				}
				last = field
				end := 0
				for end < len(part) && (part[end] >= '0' && part[end] <= '9' || strings.ContainsRune("-/,", rune(part[end]))) {
					end++
				}
				if end == 0 {
					return nil, fmt.Errorf("empty scheduling filter")
				}
				filters := strings.Split(part[:end], ",")
				part = part[end:]
				allowed := make([]bool, maxs[field]+1)
				number := func(s string) (int, error) {
					limit := 2
					if field == 1 {
						limit = 1
					}
					if len(s) == 0 || len(s) > limit {
						return 0, fmt.Errorf("invalid filter number")
					}
					return strconv.Atoi(s)
				}
				for _, filter := range filters {
					r, stepText, stepped := strings.Cut(filter, "/")
					step := 1
					from, to := mins[field], maxs[field]
					if r != "" {
						a, b, ranged := strings.Cut(r, "-")
						from, err = number(a)
						if err != nil {
							return nil, err
						}
						to = from
						if ranged {
							to, err = number(b)
							if err != nil {
								return nil, err
							}
						} else if stepped {
							return nil, fmt.Errorf("step requires a range")
						}
					}
					if from < mins[field] || to > maxs[field] || from > to {
						return nil, fmt.Errorf("scheduling range out of bounds")
					}
					if stepped {
						step, err = number(stepText)
						if err != nil || step < 1 || step > to-from {
							return nil, fmt.Errorf("invalid scheduling step")
						}
					}
					for n := from; n <= to; n += step {
						allowed[n] = true
					}
				}
				schedule.filters[field] = allowed
			}
			// Unspecified units below the finest explicit unit mean zero, not wildcard.
			for i := 2; i < 5; i++ {
				if schedule.filters[i] == nil && i > last {
					schedule.filters[i] = make([]bool, maxs[i]+1)
					schedule.filters[i][0] = true
				}
			}
			out.schedules = append(out.schedules, schedule)
		}
	}
	for _, f := range out.flexible {
		if base == 0 && f.delay == 0 {
			return nil, fmt.Errorf("zero base and zero flexible interval are incompatible")
		}
	}
	if base == 0 && len(parts) == 1 {
		return nil, fmt.Errorf("zero interval requires a custom interval")
	}
	return out, nil
}
func (i *Interval) Custom() bool { return len(i.flexible) > 0 || len(i.schedules) > 0 }
func weekday(t time.Time) int {
	d := int(t.Weekday())
	if d == 0 {
		return 7
	}
	return d
}
func (i *Interval) currentDelay(t time.Time) int64 {
	delay := i.Base
	found := false
	day, minute := weekday(t), t.Hour()*60+t.Minute()
	for _, f := range i.flexible {
		if day >= f.first && day <= f.last && minute >= f.start && minute < f.end {
			if !found || f.delay < delay {
				delay = f.delay
			}
			found = true
		}
	}
	return delay
}
func (i *Interval) boundary(t time.Time) time.Time {
	var next time.Time
	for d := 0; d <= 7; d++ {
		day := time.Date(t.Year(), t.Month(), t.Day()+d, 0, 0, 0, 0, t.Location())
		for _, f := range i.flexible {
			if weekday(day) < f.first || weekday(day) > f.last {
				continue
			}
			for _, minute := range []int{f.start, f.end} {
				v := time.Date(day.Year(), day.Month(), day.Day(), minute/60, minute%60, 0, 0, t.Location())
				if v.After(t) && (next.IsZero() || v.Before(next)) {
					next = v
				}
			}
		}
	}
	// Offset transitions can enter/leave a flexible period without a clock boundary.
	_, end := t.ZoneBounds()
	if !end.IsZero() && end.After(t) && (next.IsZero() || end.Before(next)) {
		next = end
	}
	return next
}
func minTime(a, b time.Time) time.Time {
	if a.IsZero() || !b.IsZero() && b.Before(a) {
		return b
	}
	return a
}
func (i *Interval) Next(now time.Time, seed uint64) time.Time {
	var next time.Time
	t := now
	limit := now.AddDate(1, 0, 1)
	for attempt := 0; t.Before(limit); attempt++ {
		delay := i.currentDelay(t)
		var candidate time.Time
		if delay > 0 {
			n := t.Unix()/delay*delay + int64(seed%uint64(delay))
			if attempt == 0 {
				for n <= now.Unix() {
					n += delay
				}
			} else {
				for n < t.Unix() {
					n += delay
				}
			}
			candidate = time.Unix(n, 0).In(now.Location())
		}
		boundary := i.boundary(t)
		if !boundary.IsZero() && (candidate.IsZero() || !candidate.Before(boundary)) {
			t = boundary
			continue
		}
		next = candidate
		break
	}
	for _, schedule := range i.schedules {
		next = minTime(next, schedule.next(now))
	}
	return next
}
func (c calendarInterval) next(now time.Time) time.Time {
	match := func(field, n int) bool { return c.filters[field] == nil || c.filters[field][n] }
	minute := now.Truncate(time.Minute)
	limit := now.AddDate(1, 0, 1)
	for minute.Before(limit) {
		local := minute.In(now.Location())
		var jump time.Time
		if !match(0, local.Day()) || !match(1, weekday(local)) {
			jump = time.Date(local.Year(), local.Month(), local.Day()+1, 0, 0, 0, 0, local.Location())
		} else if !match(2, local.Hour()) {
			jump = minute.Add(time.Duration(60-local.Minute()) * time.Minute)
		} else if !match(3, local.Minute()) {
			jump = minute.Add(time.Minute)
		} else {
			for second := 0; second < 60; second++ {
				if match(4, second) {
					candidate := minute.Add(time.Duration(second) * time.Second)
					if candidate.After(now) {
						return candidate
					}
				}
			}
			jump = minute.Add(time.Minute)
		}
		// Walking the instant timeline preserves both copies of a repeated DST hour.
		_, zoneEnd := local.ZoneBounds()
		if !zoneEnd.IsZero() && zoneEnd.After(minute) && zoneEnd.Before(jump) {
			jump = zoneEnd
		}
		if !jump.After(minute) {
			jump = minute.Add(time.Minute)
		}
		minute = jump
	}
	return time.Time{}
}
