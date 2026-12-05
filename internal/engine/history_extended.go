package engine

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

func init() {
	for _, name := range []string{"rate", "monoinc", "monodec", "changecount", "fuzzytime", "percentile"} {
		functions[name] = true
	}
}

func validateHistoryParameters(fn string, args []string) error {
	if fn == "forecast" || fn == "timeleft" {
		_, err := predictionParameters(fn, args)
		return err
	}
	max := 2
	switch fn {
	case "count", "find", "countunique":
		max = 4
	case "logsource", "logeventid", "nodata", "monoinc", "monodec", "changecount", "percentile":
		max = 3
	}
	if len(args) > max {
		return fmt.Errorf("too many %s parameters", fn)
	}
	if len(args) > 2 {
		mode := argumentString(args[2])
		switch fn {
		case "nodata":
			if mode != "" && mode != "strict" {
				return fmt.Errorf("nodata mode must be strict")
			}
		case "monoinc", "monodec":
			if mode != "weak" && mode != "strict" && mode != "" {
				return fmt.Errorf("monotonic mode must be weak or strict")
			}
		case "changecount":
			if mode != "all" && mode != "inc" && mode != "dec" && mode != "" {
				return fmt.Errorf("invalid changecount mode")
			}
		case "percentile":
			n, err := strconv.ParseFloat(args[2], 64)
			if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > 100 || math.Abs(n*10000-math.Round(n*10000)) > 1e-6 {
				return fmt.Errorf("percentile must be 0..100 with at most four decimal places")
			}
		}
	}
	if fn == "percentile" && len(args) != 3 {
		return fmt.Errorf("percentile requires a percentage")
	}
	if fn == "rate" && (len(args) != 2 || strings.Contains(args[1], "#") || args[1] == "") {
		return fmt.Errorf("rate requires a time period")
	}
	return nil
}

// Samples are in descending timestamp order. Counter resets add the preceding
// counter value; endpoint extrapolation follows PromQL rate rather than delta/time.
func counterRate(samples []store.Sample, w historyWindow) val {
	if len(samples) < 2 || !w.Period || w.End <= w.Since {
		return val{}
	}
	oldest, newest := samples[len(samples)-1], samples[0]
	deltaSec := func(c1, ns1, c2, ns2 int64) float64 {
		return float64(c1-c2) + float64(ns1-ns2)/1e9
	}
	elapsed := deltaSec(newest.Clock, newest.NS, oldest.Clock, oldest.NS)
	if elapsed <= 0 {
		return val{}
	}
	first, err := strconv.ParseFloat(oldest.Value, 64)
	if err != nil || !finiteFloat(first) || first < 0 {
		return val{}
	}
	previous, delta := first, 0.0
	for i := len(samples) - 2; i >= 0; i-- {
		n, err := strconv.ParseFloat(samples[i].Value, 64)
		if err != nil || !finiteFloat(n) || n < 0 {
			return val{}
		}
		if n < previous {
			delta += n
		} else {
			delta += n - previous
		}
		previous = n
	}
	start := deltaSec(oldest.Clock, oldest.NS, w.Since, w.NS)
	end := deltaSec(w.End, w.NS, newest.Clock, newest.NS)
	average := elapsed / float64(len(samples)-1)
	if delta > 0 {
		start = math.Min(start, elapsed*first/delta)
	}
	if start >= average*1.1 {
		start = average / 2
	}
	if end >= average*1.1 {
		end = average / 2
	}
	return num(delta * (elapsed + start + end) / elapsed / float64(w.End-w.Since))
}
func extendedHistory(fn string, args []string, hs []store.Sample, w historyWindow, clock int64) (val, bool) {
	switch fn {
	case "rate":
		return counterRate(hs, w), true
	case "fuzzytime":
		n, err := strconv.ParseFloat(hs[0].Value, 64)
		if err != nil || !finiteFloat(n) {
			return val{}, true
		}
		d, err := config.Duration(args[1])
		if err != nil {
			return val{}, true
		}
		return boolean(math.Abs(n-float64(clock)) <= d.Seconds()), true
	case "monoinc", "monodec", "changecount":
		mode := ""
		if len(args) > 2 {
			mode = argumentString(args[2])
		}
		if fn != "changecount" {
			for _, s := range hs {
				if s.Type != "uint" {
					return val{}, true
				}
				if _, err := strconv.ParseUint(s.Value, 10, 64); err != nil {
					return val{}, true
				}
			}
		}
		count := 0
		for i := len(hs) - 2; i >= 0; i-- {
			a, b := hs[i], hs[i+1]
			compare := strings.Compare(a.Value, b.Value)
			if a.Type == "uint" && b.Type == "uint" {
				x, ex := strconv.ParseUint(a.Value, 10, 64)
				y, ey := strconv.ParseUint(b.Value, 10, 64)
				if ex != nil || ey != nil {
					return val{}, true
				}
				compare = 0
				if x > y {
					compare = 1
				} else if x < y {
					compare = -1
				}
			} else if (a.Type == "float" || a.Type == "uint") && (b.Type == "float" || b.Type == "uint") {
				x, ex := strconv.ParseFloat(a.Value, 64)
				y, ey := strconv.ParseFloat(b.Value, 64)
				if ex != nil || ey != nil {
					return val{}, true
				}
				compare = 0
				if math.Abs(x-y) > 1e-6 {
					if x > y {
						compare = 1
					} else {
						compare = -1
					}
				}
			}
			if fn == "changecount" {
				if compare != 0 && (mode == "" || mode == "all" || mode == "inc" && compare > 0 || mode == "dec" && compare < 0) {
					count++
				}
			} else {
				if fn == "monoinc" && compare < 0 || fn == "monodec" && compare > 0 || mode == "strict" && compare == 0 {
					return num(0), true
				}
			}
		}
		if fn == "changecount" {
			return unum(uint64(count)), true
		}
		return num(1), true
	case "percentile":
		if len(args) != 3 || len(hs) == 0 {
			return val{}, true
		}
		p, err := strconv.ParseFloat(args[2], 64)
		if err != nil || !finiteFloat(p) || p < 0 || p > 100 {
			return val{}, true
		}
		values := make([]val, len(hs))
		for i, s := range hs {
			if s.Type == "uint" {
				n, err := strconv.ParseUint(s.Value, 10, 64)
				if err != nil {
					return val{}, true
				}
				values[i] = unum(n)
			} else {
				n, err := strconv.ParseFloat(s.Value, 64)
				if err != nil || !finiteFloat(n) {
					return val{}, true
				}
				values[i] = num(n)
			}
		}
		sort.Slice(values, func(i, j int) bool {
			if values[i].integer && values[j].integer {
				return values[i].u < values[j].u
			}
			return values[i].n < values[j].n
		})
		index := int(math.Ceil(float64(len(values))*p/100)) - 1
		if index < 0 {
			index = 0
		} else if index >= len(values) {
			index = len(values) - 1
		}
		return values[index], true
	}
	return val{}, false
}
