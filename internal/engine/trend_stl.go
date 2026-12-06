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

func init() { functions["trendstl"] = true }

type stlOptions struct {
	detection       int64
	frequency, span int
	deviations      float64
	algorithm       string
}

func stlSeconds(argument string) (int64, error) {
	argument = argumentString(argument)
	digits := argument
	if len(digits) > 0 && strings.ContainsRune("smhdw", rune(digits[len(digits)-1])) {
		digits = digits[:len(digits)-1]
	}
	if _, err := strconv.ParseUint(digits, 10, 32); err != nil {
		return 0, fmt.Errorf("invalid STL duration")
	}
	duration, err := config.Duration(argument)
	if err != nil || duration%time.Second != 0 || duration/time.Second > math.MaxInt32 {
		return 0, fmt.Errorf("STL duration exceeds signed seconds")
	}
	return int64(duration / time.Second), nil
}
func stlParameters(args []string) (stlOptions, error) {
	options := stlOptions{deviations: 3, algorithm: "mad"}
	if len(args) < 4 || len(args) > 7 {
		return options, fmt.Errorf("trendstl requires evaluation period, detection period and season, with up to three options")
	}
	if _, _, err := trendWindow(args[1], 1700000000, "UTC"); err != nil {
		return options, err
	}
	period, _, _ := strings.Cut(args[1], ":")
	count, _ := strconv.Atoi(period[:len(period)-1])
	hours := map[byte]int{'h': 1, 'd': 24, 'w': 168, 'M': 720, 'y': 8760}[period[len(period)-1]]
	if count*hours > 8784 {
		return options, fmt.Errorf("STL evaluation period exceeds 366 days")
	}
	detection, err := stlSeconds(args[2])
	if err != nil || detection < 3600 {
		return options, fmt.Errorf("STL detection period must be at least one hour")
	}
	options.detection = detection
	season, err := stlSeconds(args[3])
	if err != nil || season < 7200 {
		return options, fmt.Errorf("STL season must be at least two hours")
	}
	options.frequency = int(season / 3600)
	if len(args) > 4 && args[4] != "" {
		raw := argumentString(args[4])
		whole, fraction, _ := strings.Cut(raw, ".")
		if whole == "" {
			whole = "0"
		}
		if _, err = strconv.ParseUint(whole, 10, 32); err != nil || len(fraction) > 4 {
			return options, fmt.Errorf("invalid STL deviations")
		}
		if fraction != "" {
			if _, err = strconv.ParseUint(fraction, 10, 32); err != nil {
				return options, fmt.Errorf("invalid STL deviations")
			}
		}
		options.deviations, err = strconv.ParseFloat(raw, 64)
		if err != nil || options.deviations < 1 || options.deviations > math.MaxInt32 {
			return options, fmt.Errorf("STL deviations must be 1..2147483647")
		}
	}
	if len(args) > 5 && args[5] != "" {
		options.algorithm = argumentString(args[5])
	}
	if options.algorithm != "mad" && options.algorithm != "stddevpop" && options.algorithm != "stddevsamp" {
		return options, fmt.Errorf("invalid STL deviation algorithm")
	}
	if len(args) > 6 && args[6] != "" {
		span, err := strconv.ParseUint(argumentString(args[6]), 10, 31)
		if err != nil || span < 7 {
			return options, fmt.Errorf("STL seasonal window must be 7..2147483647")
		}
		options.span = int(span)
	}
	return options, nil
}
func stlAnomalyRate(remainder []float64, clocks []int64, start, end int64, options stlOptions) val {
	deviation := statistics(options.algorithm, remainder)
	if !deviation.known {
		return val{}
	}
	limit := deviation.n * options.deviations
	total, anomalies := 0, 0
	for i, value := range remainder {
		if clocks[i] >= start && clocks[i] < end {
			total++
			if math.Abs(value) > limit {
				anomalies++
			}
		}
	}
	if total == 0 {
		return num(0)
	}
	return num(float64(anomalies) / float64(total))
}
func (e *Engine) trendSTL(ctx context.Context, h *config.Host, item *config.Item, in *store.Input, r *store.Result, args []string) val {
	options, err := stlParameters(args)
	if err != nil || item.ValueType != "uint" && item.ValueType != "float" {
		return val{}
	}
	start, end, err := trendWindow(args[1], in.Value.Clock, h.Timezone)
	if err != nil || end-start < options.detection {
		return val{}
	}
	// Zabbix bounds the shift against the last included trend hour, using a
	// 365-day year for this limit even when the period uses calendar years.
	distance := in.Value.Clock - (end - 3600)
	if distance > 26*365*86400 || distance < -26*365*86400 {
		return val{}
	}
	n := (end - start) / 3600
	if n > 100000 || n <= int64(2*options.frequency) {
		return val{}
	}
	values, clocks := make([]float64, int(n)), make([]int64, int(n))
	rows, err := e.trendValuesInRange(ctx, item.ID, item.ValueType, start, end, r.State)
	if err != nil {
		return val{}
	}
	last, first := math.NaN(), math.NaN()
	ri := 0
	for i := range values {
		if i%128 == 0 && ctx.Err() != nil {
			return val{}
		}
		clock := start + int64(i)*3600
		clocks[i] = clock
		for ri < len(rows) && rows[ri].Hour < clock {
			ri++
		}
		if ri < len(rows) && rows[ri].Hour == clock {
			value, err := aggregateTrendRows(item.ValueType, "trendavg", rows[ri:ri+1])
			if err != nil {
				return val{}
			}
			if value.known {
				last = value.n
				if math.IsNaN(first) {
					first = last
				}
			}
			ri++
		}
		values[i] = last
	}
	if math.IsNaN(first) {
		return val{}
	}
	for i := range values {
		if !math.IsNaN(values[i]) {
			break
		}
		values[i] = first
	}
	_, _, remainder, err := decomposeSTL(ctx, values, options.frequency, options.span)
	if err != nil {
		return val{}
	}
	return stlAnomalyRate(remainder, clocks, end-options.detection, end, options)
}
