package engine

import (
	"context"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

var baselineFunctions = map[string]bool{"baselinewma": true, "baselinedev": true}

func init() {
	for fn := range baselineFunctions {
		functions[fn] = true
	}
}

type baselineOptions struct {
	season  byte
	count   int
	isoYear bool
}

func baselineParameters(args []string) (baselineOptions, error) {
	var options baselineOptions
	if len(args) != 4 {
		return options, fmt.Errorf("baseline function requires period:shift, season unit and season count")
	}
	unit := argumentString(args[2])
	if len(unit) != 1 || !strings.Contains("hdwMy", unit) {
		return options, fmt.Errorf("baseline season must be h, d, w, M or y")
	}
	options.season = unit[0]
	count, err := strconv.Atoi(argumentString(args[3]))
	if err != nil || count < 1 || count > 10000 {
		return options, fmt.Errorf("baseline season count must be 1..10000")
	}
	options.count = count
	if _, _, err = trendWindow(args[1], 1700000000, "UTC"); err != nil {
		return options, err
	}
	period, shift, _ := strings.Cut(args[1], ":")
	n, _ := strconv.Atoi(period[:len(period)-1])
	hours := map[byte]int{'h': 1, 'd': 24, 'w': 168, 'M': 720, 'y': 8760}[period[len(period)-1]]
	if int64(n)*int64(hours)*int64(count+1) > 100000 {
		return options, fmt.Errorf("baseline exceeds 100000 hourly lookups")
	}
	if n*hours > 8784 {
		return options, fmt.Errorf("baseline data period exceeds 366 days")
	}
	periodRank := strings.IndexByte("hdwMy", period[len(period)-1])
	for _, token := range strings.TrimPrefix(shift, "now") {
		if rank := strings.IndexRune("hdwMy", token); rank >= 0 && rank < periodRank {
			return options, fmt.Errorf("baseline shift uses a unit smaller than the data period")
		}
	}
	base := -1
	for i := 0; i+1 < len(shift); i++ {
		if shift[i] == '/' {
			base = max(base, strings.IndexByte("hdwMy", shift[i+1]))
		}
	}
	if base < 0 || strings.IndexByte("hdwMy", options.season) < base {
		return options, fmt.Errorf("baseline season is smaller than the period boundary")
	}
	if base == 2 && options.season == 'M' {
		return options, fmt.Errorf("weekly data periods cannot use month seasons")
	}
	options.isoYear = base == 2 && options.season == 'y'
	return options, nil
}

// Preserve ISO week and weekday, clipping week 53 when the preceding ISO year
// has only 52 weeks. Yearly weekly baselines shift the last included trend hour.
func previousISOYear(t time.Time) time.Time {
	year, week := t.ISOWeek()
	year--
	_, last := time.Date(year, 12, 28, 12, 0, 0, 0, t.Location()).ISOWeek()
	week = min(week, last)
	jan4 := time.Date(year, 1, 4, t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), t.Location())
	monday := jan4.AddDate(0, 0, -(int(jan4.Weekday())+6)%7)
	return monday.AddDate(0, 0, (week-1)*7+(int(t.Weekday())+6)%7)
}

func baselineRanges(args []string, clock int64, zone string, options baselineOptions) ([][2]int64, error) {
	if zone == "" {
		zone = "UTC"
	}
	loc, err := config.LoadLocation(zone)
	if err != nil {
		return nil, err
	}
	anchor := time.Unix(clock, 0).In(loc)
	ranges := make([][2]int64, 0, options.count+1)
	hours := int64(0)
	for i := 0; i <= options.count; i++ {
		var start, end int64
		if options.isoYear && i > 0 {
			last := previousISOYear(time.Unix(ranges[i-1][1]-3600, 0).In(loc))
			end = last.Unix() + 3600
			period, _, _ := strings.Cut(args[1], ":")
			first, e := config.ShiftTime(time.Unix(end, 0).In(loc), "now-"+period)
			if e != nil {
				return nil, e
			}
			start = first.Unix()
		} else {
			shifted := anchor
			if i > 0 {
				shifted, err = config.ShiftTime(anchor, fmt.Sprintf("now-%d%c", i, options.season))
				if err != nil {
					return nil, err
				}
			}
			start, end, err = trendWindowIn(args[1], shifted.Unix(), loc)
			if err != nil {
				return nil, err
			}
		}
		if end <= start || start%3600 != 0 || end%3600 != 0 {
			return nil, fmt.Errorf("baseline range is not aligned to UTC hours")
		}
		hours += (end - start) / 3600
		if hours > 100000 {
			return nil, fmt.Errorf("baseline exceeds 100000 hourly lookups")
		}
		ranges = append(ranges, [2]int64{start, end})
	}
	return ranges, nil
}
func (e *Engine) baseline(ctx context.Context, h *config.Host, item *config.Item, in *store.Input, r *store.Result, fn string, args []string) val {
	options, err := baselineParameters(args)
	if err != nil || item.ValueType != "uint" && item.ValueType != "float" {
		return val{}
	}
	ranges, err := baselineRanges(args, in.Value.Clock, h.Timezone, options)
	if err != nil {
		return val{}
	}
	values := []float64{}
	weighted, weights := 0.0, 0.0
	var keys []string
	for i, period := range ranges {
		if fn != "baselinewma" || i != 0 {
			keys = appendTrendKeys(keys, item, period[0], period[1])
		}
	}
	raw, err := e.stateValues(ctx, keys, r.State)
	if err != nil {
		return val{}
	}
	for i, period := range ranges {
		if fn == "baselinewma" && i == 0 {
			continue
		}
		hours := (period[1] - period[0]) / 3600
		value, err := aggregateTrends(item.ValueType, "trendavg", raw[:hours])
		raw = raw[hours:]
		if err != nil {
			return val{}
		}
		if !value.known {
			if i == 0 {
				return val{}
			}
			continue
		}
		values = append(values, value.n)
		if fn == "baselinewma" {
			weight := float64(options.count - i + 1)
			weights += weight
			weighted += (value.n - weighted) * (weight / weights)
		}
	}
	if fn == "baselinewma" {
		if weights == 0 {
			return val{}
		}
		return num(weighted)
	}
	if len(values) < 2 {
		return val{}
	}
	variance := statistics("stddevpop", values)
	if !variance.known {
		return val{}
	}
	if variance.n < 1e-6 {
		return num(0)
	}
	mean := 0.0
	for _, value := range values {
		mean += value / float64(len(values))
	}
	return num(math.Abs(values[0]-mean) / variance.n)
}
