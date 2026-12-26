package engine

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"zabbix-proxy/internal/config"
)

type historyWindow struct {
	Since, End, NS int64
	Count, Limit   int
	Period         bool
}

func singleHistoryValue(fn string) bool {
	switch fn {
	case "last", "strlen", "find", "lastclock", "logseverity", "logeventid", "logsource", "logtimestamp":
		return true
	}
	return false
}

func parseHistoryWindow(fn string, args []string, clock, ns int64) (historyWindow, error) {
	return parseHistoryWindowIn(fn, args, clock, ns, "")
}
func parseHistoryWindowIn(fn string, args []string, clock, ns int64, zone string) (historyWindow, error) {
	w := historyWindow{End: clock, NS: ns, Limit: 100001}
	argument := ""
	if len(args) > 1 {
		argument = args[1]
	}
	period, shift, shifted := strings.Cut(argument, ":")
	if shifted {
		if fn == "nodata" || fn == "fuzzytime" {
			return w, fmt.Errorf("%s does not support a time shift", fn)
		}
		loc := time.UTC
		if zone != "" {
			var err error
			loc, err = config.LoadLocation(zone)
			if err != nil {
				return w, err
			}
		}
		t, err := shiftHistoryTime(time.Unix(clock, ns).In(loc), shift)
		if err != nil {
			return w, err
		}
		w.End, w.NS = t.Unix(), int64(t.Nanosecond())
	}
	if strings.HasPrefix(period, "#") {
		n, err := strconv.Atoi(period[1:])
		if err != nil || n < 1 || n > 100000 || fn == "nodata" || fn == "first" || fn == "firstclock" {
			return w, fmt.Errorf("invalid history count %s", period)
		}
		w.Count, w.Limit = n, n
	} else if period != "" {
		d, err := config.Duration(period)
		if err != nil || d <= 0 || d%time.Second != 0 || (singleHistoryValue(fn) && fn != "find") {
			return w, fmt.Errorf("invalid history window %s", period)
		}
		if fn == "nodata" && d < 30*time.Second {
			return w, fmt.Errorf("nodata period must be at least 30 seconds")
		}
		w.Since = w.End - int64(d/time.Second)
		w.Period = true
	} else if fn == "nodata" || fn == "first" || fn == "firstclock" || (!singleHistoryValue(fn) && fn != "change" && fn != "diff") {
		return w, fmt.Errorf("%s requires a period", fn)
	} else if singleHistoryValue(fn) {
		w.Count, w.Limit = 1, 1
	} else if fn == "change" || fn == "diff" {
		w.Count, w.Limit = 2, 2
	}
	if fn == "fuzzytime" {
		if !w.Period {
			return w, fmt.Errorf("fuzzytime requires seconds")
		}
		w.Count, w.Limit = 1, 1
		w.Since = 0
		w.Period = false
	}
	if fn == "last_foreach_window" && w.Period {
		w.Limit = 1
	}
	return w, nil
}

// Relative shifts use the sample's clock, never its Windows log timestamp.
// Calendar boundaries use the explicitly configured server timezone.
func shiftHistoryTime(t time.Time, expression string) (time.Time, error) {
	return config.ShiftTime(t, expression)
}
