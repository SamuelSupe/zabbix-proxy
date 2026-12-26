package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"math/bits"
	"strconv"
	"strings"
	"time"

	"zabbix-proxy/internal/config"
	"zabbix-proxy/internal/store"
)

var trendFunctions = map[string]bool{"trendavg": true, "trendcount": true, "trendmax": true, "trendmin": true, "trendsum": true}

func init() {
	for name := range trendFunctions {
		functions[name] = true
	}
}

// The sum is decimal, avoiding conversion of uint64 history through float64.
// Zabbix's integer hourly average is truncated before cross-hour aggregation.
type hourlyTrend struct {
	Count               uint64
	Type, Sum, Min, Max string
}

func trendKey(id, hour int64, kind string) string {
	var buf [64]byte
	out := append(buf[:0], "trend:"...)
	out = strconv.AppendInt(out, id, 10)
	out = append(out, ':')
	out = append(out, kind...)
	out = append(out, ':')
	out = strconv.AppendInt(out, hour, 10)
	return string(out)
}

func formatHourlyTrend(t hourlyTrend) string {
	var buf [192]byte
	out := append(buf[:0], `{"Count":`...)
	out = strconv.AppendUint(out, t.Count, 10)
	out = append(out, `,"Type":"`...)
	out = append(out, t.Type...)
	out = append(out, `","Sum":"`...)
	out = append(out, t.Sum...)
	out = append(out, `","Min":"`...)
	out = append(out, t.Min...)
	out = append(out, `","Max":"`...)
	out = append(out, t.Max...)
	out = append(out, `"}`...)
	return string(out)
}

func parseHourlyTrend(raw string, out *hourlyTrend) error {
	if s, ok := strings.CutPrefix(raw, `{"Count":`); ok {
		if cntStr, rest, ok := strings.Cut(s, `,"Type":"`); ok {
			if cnt, err := strconv.ParseUint(cntStr, 10, 64); err == nil {
				if typ, rest, ok := strings.Cut(rest, `","Sum":"`); ok {
					if sum, rest, ok := strings.Cut(rest, `","Min":"`); ok {
						if lo, rest, ok := strings.Cut(rest, `","Max":"`); ok {
							if hi, ok := strings.CutSuffix(rest, `"}`); ok &&
								!strings.ContainsAny(typ, `"\\`) && !strings.ContainsAny(sum, `"\\`) &&
								!strings.ContainsAny(lo, `"\\`) && !strings.ContainsAny(hi, `"\\`) {
								*out = hourlyTrend{Count: cnt, Type: typ, Sum: sum, Min: lo, Max: hi}
								return nil
							}
						}
					}
				}
			}
		}
	}
	return json.Unmarshal([]byte(raw), out)
}

func (e *Engine) accumulateTrend(ctx context.Context, item config.Item, sample store.Sample, r *store.Result, pending map[string]string) error {
	if item.Trends == "0" || sample.Type != "float" && sample.Type != "uint" {
		return nil
	}
	key := trendKey(item.ID, sample.Clock/3600*3600, sample.Type)
	raw, ok := pending[key]
	if !ok {
		var err error
		raw, err = e.readState(ctx, key)
		if err != nil {
			return err
		}
	}
	var t hourlyTrend
	if raw != "" {
		if err := parseHourlyTrend(raw, &t); err != nil {
			return err
		}
		if t.Type != sample.Type {
			return fmt.Errorf("trend value type changed without a new item ID")
		}
	}
	if t.Count == math.MaxUint64 {
		return fmt.Errorf("trend count overflow")
	}
	if t.Count == 0 {
		t.Type = sample.Type
		if sample.Type == "uint" {
			if _, err := strconv.ParseUint(sample.Value, 10, 64); err != nil {
				return err
			}
			t.Sum = sample.Value
		} else {
			n, err := strconv.ParseFloat(sample.Value, 64)
			if err != nil || !finiteFloat(n) {
				return fmt.Errorf("invalid finite float trend sample")
			}
			t.Sum = new(big.Float).SetPrec(128).SetFloat64(n).Text('g', 40)
		}
		t.Min = sample.Value
		t.Max = sample.Value
		t.Count = 1
		if r.State == nil {
			r.State = map[string]string{}
		}
		r.State[key] = formatHourlyTrend(t)
		return nil
	}
	if sample.Type == "uint" {
		n, err := strconv.ParseUint(sample.Value, 10, 64)
		if err != nil {
			return err
		}
		low, err := strconv.ParseUint(t.Min, 10, 64)
		if err != nil {
			return err
		}
		high, err := strconv.ParseUint(t.Max, 10, 64)
		if err != nil {
			return err
		}
		if n < low {
			t.Min = sample.Value
		}
		if n > high {
			t.Max = sample.Value
		}
		sum, err := strconv.ParseUint(t.Sum, 10, 64)
		total, carry := bits.Add64(sum, n, 0)
		if err == nil && carry == 0 {
			t.Sum = strconv.FormatUint(total, 10)
		} else {
			wide, ok := new(big.Int).SetString(t.Sum, 10)
			if !ok || wide.Sign() < 0 {
				return fmt.Errorf("invalid trend sum")
			}
			t.Sum = wide.Add(wide, new(big.Int).SetUint64(n)).String()
		}
	} else {
		n, err := strconv.ParseFloat(sample.Value, 64)
		if err != nil || !finiteFloat(n) {
			return fmt.Errorf("invalid finite float trend sample")
		}
		sum, _, err := big.ParseFloat(t.Sum, 10, 128, big.ToNearestEven)
		if err != nil || sum.IsInf() {
			return fmt.Errorf("invalid trend sum")
		}
		sum.Add(sum, new(big.Float).SetPrec(128).SetFloat64(n))
		if sum.IsInf() {
			return fmt.Errorf("trend sum overflow")
		}
		t.Sum = sum.Text('g', 40)

		low, lerr := strconv.ParseFloat(t.Min, 64)
		high, herr := strconv.ParseFloat(t.Max, 64)
		if lerr != nil || herr != nil || !finiteFloat(low) || !finiteFloat(high) {
			return fmt.Errorf("invalid trend bounds")
		}
		if n < low {
			t.Min = sample.Value
		}
		if n > high {
			t.Max = sample.Value
		}
	}
	t.Count++
	if r.State == nil {
		r.State = map[string]string{}
	}
	r.State[key] = formatHourlyTrend(t)
	return nil
}
func trendWindow(argument string, clock int64, zone string) (int64, int64, error) {
	loc := time.UTC
	if zone != "" {
		var err error
		loc, err = config.LoadLocation(zone)
		if err != nil {
			return 0, 0, err
		}
	}
	return trendWindowIn(argument, clock, loc)
}

func trendWindowIn(argument string, clock int64, loc *time.Location) (int64, int64, error) {
	period, shift, ok := strings.Cut(argument, ":")
	if !ok || len(period) < 2 {
		return 0, 0, fmt.Errorf("trend period requires time shift")
	}
	n, err := strconv.Atoi(period[:len(period)-1])
	unit := period[len(period)-1]
	if err != nil || n < 1 || n > 100000 || !strings.ContainsRune("hdwMy", rune(unit)) {
		return 0, 0, fmt.Errorf("invalid trend period")
	}
	// A trend query operates on completed hours; minute/second shifts are invalid.
	for _, ch := range shift {
		if ch == 's' || ch == 'm' {
			return 0, 0, fmt.Errorf("trend time shift must use hours or larger units")
		}
	}
	if !strings.Contains(shift, "/") {
		return 0, 0, fmt.Errorf("trend shift requires a calendar boundary")
	}
	end, err := shiftHistoryTime(time.Unix(clock, 0).In(loc), shift)
	if err != nil {
		return 0, 0, err
	}
	start, err := shiftHistoryTime(end, "now-"+period)
	if err != nil {
		return 0, 0, err
	}
	if end.Sub(start).Hours() > 100000 {
		return 0, 0, fmt.Errorf("trend window exceeds 100000 hours")
	}
	// Trend rows represent complete UTC hours. A local calendar boundary can
	// split a bucket in zones with a fractional UTC offset.
	first := start.Truncate(time.Hour)
	if first.Before(start) {
		first = first.Add(time.Hour)
	}
	return first.Unix(), end.Truncate(time.Hour).Unix(), nil
}
func (e *Engine) trend(ctx context.Context, h *config.Host, item *config.Item, in *store.Input, r *store.Result, fn string, args []string) val {
	if len(args) != 2 || item.ValueType != "float" && item.ValueType != "uint" {
		return val{}
	}
	start, end, err := trendWindow(args[1], in.Value.Clock, h.Timezone)
	if err != nil {
		return val{}
	}
	value, _ := e.trendRange(ctx, item, r, fn, start, end)
	return value
}

// An empty range is Unknown without an error. Seasonal functions may skip it;
// corrupt or unrepresentable data must not be treated as a missing season.
func (e *Engine) trendRange(ctx context.Context, item *config.Item, r *store.Result, fn string, start, end int64) (val, error) {
	rows, err := e.trendValuesInRange(ctx, item.ID, item.ValueType, start, end, r.State)
	if err != nil {
		return val{}, err
	}
	if len(rows) == 0 {
		if fn == "trendcount" {
			return unum(0), nil
		}
		return val{}, nil
	}
	return aggregateTrendRows(item.ValueType, fn, rows)
}
func appendTrendKeys(keys []string, item *config.Item, start, end int64) []string {
	for hour := start; hour < end; hour += 3600 {
		keys = append(keys, trendKey(item.ID, hour, item.ValueType))
	}
	return keys
}
func aggregateTrends(kind, fn string, values []string) (val, error) {
	return aggregateTrendSlice(kind, fn, len(values), func(i int) string { return values[i] })
}
func aggregateTrendRows(kind, fn string, rows []store.TrendValue) (val, error) {
	return aggregateTrendSlice(kind, fn, len(rows), func(i int) string { return rows[i].Value })
}
func aggregateTrendSlice(kind, fn string, n int, at func(int) string) (val, error) {
	count := uint64(0)
	var sumBig *big.Float
	var weightedBig *big.Float
	sumFloat := 0.0
	useBig := false
	minimum, maximum := math.Inf(1), math.Inf(-1)
	promoteToBig := func() {
		if !useBig {
			useBig = true
			sumBig = new(big.Float).SetPrec(128).SetFloat64(sumFloat)
			weightedBig = new(big.Float).SetPrec(128)
		}
	}
	for i := range n {
		raw := at(i)
		if raw == "" {
			continue
		}
		var t hourlyTrend
		if parseHourlyTrend(raw, &t) != nil || t.Count == 0 || t.Type != kind {
			return val{}, fmt.Errorf("invalid or unrepresentable trend data")
		}
		low, err := strconv.ParseFloat(t.Min, 64)
		if err != nil || !finiteFloat(low) {
			return val{}, fmt.Errorf("invalid or unrepresentable trend data")
		}
		high, err := strconv.ParseFloat(t.Max, 64)
		if err != nil || !finiteFloat(high) {
			return val{}, fmt.Errorf("invalid or unrepresentable trend data")
		}
		if math.MaxUint64-count < t.Count {
			return val{}, fmt.Errorf("invalid or unrepresentable trend data")
		}
		if t.Type == "uint" {
			if u, uerr := strconv.ParseUint(t.Sum, 10, 64); uerr == nil && !useBig {
				q := (u / t.Count) * t.Count
				if q <= (1<<53) && sumFloat <= 1e15 {
					sumFloat += float64(q)
				} else {
					promoteToBig()
					weightedBig.SetUint64(q)
					sumBig.Add(sumBig, weightedBig)
				}
			} else {
				promoteToBig()
				bi, ok := new(big.Int).SetString(t.Sum, 10)
				if !ok {
					return val{}, fmt.Errorf("invalid or unrepresentable trend data")
				}
				c := new(big.Int).SetUint64(t.Count)
				bi.Quo(bi, c)
				bi.Mul(bi, c)
				weightedBig.SetInt(bi)
				sumBig.Add(sumBig, weightedBig)
			}
		} else {
			if !useBig {
				if f, ferr := strconv.ParseFloat(t.Sum, 64); ferr == nil && math.Abs(f) < 1e150 && math.Abs(sumFloat) < 1e150 {
					sumFloat += f
				} else {
					promoteToBig()
				}
			}
			if useBig {
				w, _, perr := big.ParseFloat(t.Sum, 10, 128, big.ToNearestEven)
				if perr != nil || w.IsInf() {
					return val{}, fmt.Errorf("invalid or unrepresentable trend data")
				}
				sumBig.Add(sumBig, w)
				if sumBig.IsInf() {
					return val{}, fmt.Errorf("trend value is too large")
				}
			}
		}
		count += t.Count
		minimum = math.Min(minimum, low)
		maximum = math.Max(maximum, high)
	}
	if count == 0 {
		if fn == "trendcount" {
			return unum(0), nil
		}
		return val{}, nil
	}
	switch fn {
	case "trendavg":
		var value float64
		if !useBig {
			value = sumFloat / float64(count)
		} else {
			sumBig.Quo(sumBig, new(big.Float).SetPrec(128).SetUint64(count))
			value, _ = sumBig.Float64()
		}
		if result := num(value); result.known {
			return result, nil
		}
		return val{}, fmt.Errorf("trend value is too large")
	case "trendcount":
		return unum(count), nil
	case "trendmin":
		return num(minimum), nil
	case "trendmax":
		return num(maximum), nil
	case "trendsum":
		var value float64
		if !useBig {
			value = sumFloat
		} else {
			value, _ = sumBig.Float64()
		}
		if result := num(value); result.known {
			return result, nil
		}
		return val{}, fmt.Errorf("trend value is too large")
	}
	return val{}, fmt.Errorf("invalid or unrepresentable trend data")
}

func onlyTrendWindows(expressions ...*expr) []string {
	windows := []string{}
	mixed := false
	var walk func(*expr)
	walk = func(x *expr) {
		if x == nil {
			return
		}
		if timeFunctions[x.op] {
			mixed = true
		}
		if x.args != nil && x.op != "trigger_value" {
			if (x.op == "trendstl" && len(x.args) >= 4) || (trendFunctions[x.op] && len(x.args) == 2) || (baselineFunctions[x.op] && len(x.args) == 4) {
				windows = append(windows, x.args[1])
			} else {
				mixed = true
			}
		}
		walk(x.left)
		walk(x.right)
		for _, child := range x.values {
			walk(child)
		}
	}
	for _, tree := range expressions {
		walk(tree)
	}
	if mixed {
		return nil
	}
	return windows
}
